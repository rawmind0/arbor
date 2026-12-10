package plan

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/test/examples"
)

// What every example builds (tags, platforms, Dockerfiles, BASE and args per
// image) is checked end to end in test/integration (TestExamplesPlan). These
// tests cover the generator's own choices.

// commandNames returns, per queue ID, the image names in command order.
func commandNames(p *BuildPlan) map[string][]string {
	out := map[string][]string{}
	for _, q := range p.Queues {
		for _, c := range q.Commands {
			out[q.ID] = append(out[q.ID], c.ImageName)
		}
	}
	return out
}

// Changed-only plans cover every source: only the changed images and their
// dependents, in build order, each in its own source's queue.
func TestGenerateChanged_PerSource(t *testing.T) {
	cfg := examples.Load(t, "multisource")
	cfg.Config.Mode = string(builder.ModeMock)
	cfg.Sources["main"].Images["web-base"].Changed = true
	cfg.Sources["services"].Images["api-base"].Images["api"].Changed = true

	p, err := NewGenerator(cfg).GenerateChanged()
	if err != nil {
		t.Fatal(err)
	}
	got := commandNames(p)
	want := map[string][]string{
		"main":     {"web-base", "admin", "site"},
		"services": {"api"},
	}
	for id, names := range want {
		if !slices.Equal(got[id], names) {
			t.Errorf("queue %s = %v, want %v", id, got[id], names)
		}
	}
	if len(got) != len(want) || p.Metadata.TotalImages != 4 || !p.Metadata.ChangedOnly {
		t.Errorf("queues = %v, total = %d, changedOnly = %v", got, p.Metadata.TotalImages, p.Metadata.ChangedOnly)
	}
}

func TestGenerateChanged_NothingChanged(t *testing.T) {
	cfg := examples.Load(t, "multisource")
	p, err := NewGenerator(cfg).GenerateChanged()
	if err != nil {
		t.Fatal(err)
	}
	if p.GetTotalCommands() != 0 || len(p.Queues) != 0 {
		t.Errorf("expected an empty plan, got %v", commandNames(p))
	}
}

// Queues follow the sources: the config file's first, then --sources by name.
func TestGenerate_QueueOrder(t *testing.T) {
	p := planFromExample(t, "multisource", builder.ModeMock)
	var ids []string
	for _, q := range p.Queues {
		ids = append(ids, q.ID)
	}
	if !slices.Equal(ids, []string{"main", "services"}) {
		t.Errorf("queues = %v, want [main services]", ids)
	}
}

// BASE is added to the command's build args only; the image's configured args
// are left untouched.
func TestGenerate_DoesNotMutateImageArgs(t *testing.T) {
	cfg := examples.Load(t, "hierarchy")
	if _, err := NewGenerator(cfg).Generate(); err != nil {
		t.Fatal(err)
	}
	nodejs := cfg.Sources["main"].Images["ubuntu"].Images["nodejs"]
	if _, ok := nodejs.Args["BASE"]; ok || len(nodejs.Args) != 1 {
		t.Errorf("nodejs args mutated: %v", nodejs.Args)
	}
}

// Push (multiarch example), after login: every image, single-arch (agent,
// amd64 only, and its child) or multi-arch, is one buildx build that pushes.
func TestGenerate_Push(t *testing.T) {
	cfg := examples.Load(t, "multiarch")
	p, err := NewGenerator(cfg).Generate()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Login) == 0 {
		t.Error("expected plan.Login to be set when pushing")
	}
	for _, c := range p.Queues[0].Commands {
		if len(c.Steps) != 1 {
			t.Fatalf("%s: want 1 step, got %v", c.ImageName, c.Steps)
		}
		build := strings.Join(c.Steps[0], " ")
		for _, w := range []string{"docker buildx build", "--platform " + c.Architecture, "-t " + c.ImageTag, "--push"} {
			if !strings.Contains(build, w) {
				t.Errorf("%s: %q missing %q", c.ImageName, build, w)
			}
		}
	}
}

// Without push the same images, multi-arch ones too, build their own platforms
// into the local image store (--load), with no login or push.
func TestGenerate_NoPushBuildsAllArches(t *testing.T) {
	cfg := examples.Load(t, "multiarch")
	cfg.Config.Push = false
	p, err := NewGenerator(cfg).Generate()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Login) != 0 {
		t.Error("non-push plan should have no login")
	}
	for _, c := range p.Queues[0].Commands {
		s := strings.Join(c.Steps[0], " ")
		if len(c.Steps) != 1 || !strings.Contains(s, "--platform "+c.Architecture) || !strings.Contains(s, "--load") || strings.Contains(s, "--push") {
			t.Errorf("%s: want one build for %s, loaded and not pushed: %v", c.ImageName, c.Architecture, c.Steps)
		}
	}
}

// Without a commit to point to (outside git, or in a repository before its
// first commit) the plan has no git info and images no revision label.
func TestGenerate_NoRevisionWithoutCommit(t *testing.T) {
	examples.Files(t, map[string]string{
		"config.yaml":         "images:\n  base:\n    version: 1.0.0\n",
		"src/Dockerfile.base": "FROM alpine:3.20\n",
	})
	cfg := examples.LoadFrom(t, "config.yaml")
	for _, state := range []string{"outside git", "no commits"} {
		if state == "no commits" {
			if out, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
		}
		p, err := NewGenerator(cfg).Generate()
		if err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		if rev, ok := p.Queues[0].Commands[0].Labels[RevisionLabel]; ok {
			t.Errorf("%s: unexpected %s=%s", state, RevisionLabel, rev)
		}
		if p.Metadata.GitInfo != nil {
			t.Errorf("%s: unexpected git info %+v", state, p.Metadata.GitInfo)
		}
	}
}

// In a repository the plan records the branch, HEAD commit and clean state,
// read once and matching the images' revision label.
func TestGenerate_GitInfo(t *testing.T) {
	repo := examples.Repo(t, examples.Minimal)
	head := repo.Git("rev-parse", "HEAD")
	for _, dirty := range []bool{false, true} {
		if dirty {
			repo.Append(examples.Dockerfile(examples.Minimal, "app"), "# edit\n")
		}
		p, err := NewGenerator(examples.LoadRepo(t, examples.Minimal)).Generate()
		if err != nil {
			t.Fatal(err)
		}
		want := GitInfo{Branch: "feature", Commit: head, IsClean: !dirty}
		if p.Metadata.GitInfo == nil || *p.Metadata.GitInfo != want {
			t.Errorf("dirty=%v: git info = %+v, want %+v", dirty, p.Metadata.GitInfo, want)
		}
		label := head
		if dirty {
			label += "-dirty"
		}
		for _, c := range p.Queues[0].Commands {
			if c.Labels[RevisionLabel] != label {
				t.Errorf("dirty=%v: %s %s = %q, want %q", dirty, c.ImageName, RevisionLabel, c.Labels[RevisionLabel], label)
			}
		}
	}
}
