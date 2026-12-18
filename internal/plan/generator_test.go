package plan

import (
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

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

// Changed-only plans cover every source: the changed images and their
// dependents, in build order, each in its own source's queue, plus the
// unchanged parents they build FROM, built only if missing.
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
		"main":     {"web-base", "web-base_admin", "web-base_site"},
		"services": {"api-base", "api-base_api"},
	}
	for id, names := range want {
		if !slices.Equal(got[id], names) {
			t.Errorf("queue %s = %v, want %v", id, got[id], names)
		}
	}
	if len(got) != len(want) || p.Metadata.TotalImages != 5 || !p.Metadata.ChangedOnly {
		t.Errorf("queues = %v, total = %d, changedOnly = %v", got, p.Metadata.TotalImages, p.Metadata.ChangedOnly)
	}

	// Every child depends on its parent's command; api-base is unchanged, so
	// it is built only if missing (the dry-run checks of the docker builder).
	dependsOn, conditional := map[string]string{}, map[string]bool{}
	for _, q := range p.Queues {
		for _, c := range q.Commands {
			dependsOn[c.ImageName] = c.DependsOn
			conditional[c.ImageName] = len(c.OnlyIfMissing) > 0
		}
	}
	wantDeps := map[string]string{
		"web-base": "", "web-base_admin": "acme/web-base:1.0.2", "web-base_site": "acme/web-base:1.0.2",
		"api-base": "", "api-base_api": "acme/api-base:1.0.2",
	}
	if !maps.Equal(dependsOn, wantDeps) {
		t.Errorf("depends_on = %v, want %v", dependsOn, wantDeps)
	}
	wantConditional := map[string]bool{
		"web-base": false, "web-base_admin": false, "web-base_site": false, "api-base": true, "api-base_api": false,
	}
	if !maps.Equal(conditional, wantConditional) {
		t.Errorf("built only if missing = %v, want %v", conditional, wantConditional)
	}
}

// A deep changed image needs its whole chain of unchanged ancestors, each
// built only if missing, with each builder's checks (local, then registry;
// with push, the registry only).
// A full plan has no conditional image.
func TestGenerateChanged_NeededParents(t *testing.T) {
	cfg := examples.Load(t, examples.Hierarchy)
	cfg.Sources["main"].Images["ubuntu"].Images["nodejs"].Images["frontend"].Changed = true
	for builderName, want := range map[string][]string{
		"docker":  {"docker image inspect acme/ubuntu:22.04.2", "docker buildx imagetools inspect acme/ubuntu:22.04.2"},
		"podman":  {"podman manifest exists acme/ubuntu:22.04.2", "podman manifest inspect docker://acme/ubuntu:22.04.2"},
		"buildah": {"buildah manifest inspect acme/ubuntu:22.04.2", "buildah manifest inspect docker://acme/ubuntu:22.04.2"},
	} {
		cfg.Config.Builder = builderName
		p, err := NewGenerator(cfg).GenerateChanged()
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		checks := map[string][]string{}
		for _, c := range p.Queues[0].Commands {
			names = append(names, c.ImageName)
			for _, s := range c.OnlyIfMissing {
				checks[c.ImageName] = append(checks[c.ImageName], strings.Join(s.Args, " "))
			}
		}
		if want := []string{"ubuntu", "ubuntu_nodejs", "ubuntu_nodejs_frontend"}; !slices.Equal(names, want) {
			t.Errorf("%s: plan = %v, want %v", builderName, names, want)
		}
		if !slices.Equal(checks["ubuntu"], want) || len(checks["ubuntu_nodejs"]) != 2 || len(checks["ubuntu_nodejs_frontend"]) != 0 {
			t.Errorf("%s: checks = %v", builderName, checks)
		}
	}

	// With push only the registry counts: a parent that is only local would
	// never be pushed.
	cfg.Config.Builder, cfg.Config.Push = "docker", true
	p, err := NewGenerator(cfg).GenerateChanged()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range p.Queues[0].Commands[:2] {
		if len(c.OnlyIfMissing) != 1 || strings.Join(c.OnlyIfMissing[0].Args, " ") != "docker buildx imagetools inspect "+c.ImageTag {
			t.Errorf("push: %s checks = %v, want the registry only", c.ImageName, c.OnlyIfMissing)
		}
	}
	cfg.Config.Push = false

	full, err := NewGenerator(cfg).Generate()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range full.Queues[0].Commands {
		if len(c.OnlyIfMissing) > 0 {
			t.Errorf("full plan: %s is conditional", c.ImageName)
		}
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

// Push (multiarch example), after the login: every image, single-arch (agent,
// amd64 only, and its child) or multi-arch, is one buildx build that pushes.
func TestGenerate_Push(t *testing.T) {
	cfg := examples.Load(t, "multiarch")
	p, err := NewGenerator(cfg).Generate()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Login) != 1 {
		t.Errorf("login = %v, want one login step", p.Login)
	}
	for _, c := range p.Queues[0].Commands {
		if len(c.Steps) != 1 {
			t.Fatalf("%s: want 1 step, got %v", c.ImageName, c.Steps)
		}
		build := strings.Join(c.Steps[0].Args, " ")
		for _, w := range []string{"docker buildx build", "--platform " + c.Architecture, "-t " + c.ImageTag, "--push"} {
			if !strings.Contains(build, w) {
				t.Errorf("%s: %q missing %q", c.ImageName, build, w)
			}
		}
	}
}

// Without push the same images, multi-arch ones too, build their own platforms
// into the local image store (--load), not pushed. The login stays (to the
// configured registry): a build may pull a parent from it.
func TestGenerate_NoPushBuildsAllArches(t *testing.T) {
	cfg := examples.Load(t, "multiarch")
	cfg.Config.Push = false
	p, err := NewGenerator(cfg).Generate()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Login) != 1 || !strings.HasSuffix(strings.Join(p.Login[0].Args, " "), "--password-stdin registry.example.com") {
		t.Errorf("login = %v, want the login to registry.example.com", p.Login)
	}
	for _, c := range p.Queues[0].Commands {
		s := strings.Join(c.Steps[0].Args, " ")
		if len(c.Steps) != 1 || !strings.Contains(s, "--platform "+c.Architecture) || !strings.Contains(s, "--load") || strings.Contains(s, "--push") {
			t.Errorf("%s: want one build for %s, loaded and not pushed: %v", c.ImageName, c.Architecture, c.Steps)
		}
	}
}

// Without architectures, the build commands have no --platform: each image is
// built for the builder's own platform, wherever the plan runs.
func TestGenerate_NoArchitecturesNoPlatform(t *testing.T) {
	for _, b := range []string{builder.BuilderDocker, builder.BuilderPodman} {
		t.Run(b, func(t *testing.T) {
			cfg := examples.Files(t, map[string]string{
				"config.yaml": "config:\n  builder: " + b + "\n  registry:\n    owner: test\n" +
					"images:\n  base:\n    version: 1.0.0\n    base_image: alpine:3.20\n    images:\n      app:\n        version: 1.0.0\n",
				"src/Dockerfile.base": "ARG BASE\nFROM ${BASE}\n",
				"src/Dockerfile.app":  "ARG BASE\nFROM ${BASE}\n",
			})
			p, err := NewGenerator(cfg).Generate()
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range p.Queues[0].Commands {
				for _, step := range c.Steps {
					if slices.ContainsFunc(step.Args, func(a string) bool { return strings.HasPrefix(a, "--platform") || a == "--jobs" }) {
						t.Errorf("%s: want no --platform (nor --jobs): %v", c.ImageName, step.Args)
					}
				}
				if c.Architecture != "" || c.PlatformLabel() != NativePlatform || c.PlatformCount() != 1 {
					t.Errorf("%s: architecture %q, label %q, count %d; want none, %q, 1",
						c.ImageName, c.Architecture, c.PlatformLabel(), c.PlatformCount(), NativePlatform)
				}
			}
		})
	}
}

// Without a commit to point to (outside git, or in a repository before its
// first commit) the plan has no git info and images no revision label.
func TestGenerate_NoRevisionWithoutCommit(t *testing.T) {
	examples.Files(t, map[string]string{
		"config.yaml":         "config:\n  registry:\n    owner: test\nimages:\n  base:\n    version: 1.0.1\n",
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
		want := GitInfo{Branch: "feature", Commit: head, IsClean: !dirty, BaseRef: "master"}
		if p.Metadata.GitInfo == nil || *p.Metadata.GitInfo != want {
			t.Errorf("dirty=%v: git info = %+v, want %+v", dirty, p.Metadata.GitInfo, want)
		}
		if want := "examples/minimal/config.yaml"; p.Metadata.ConfigFile != want {
			t.Errorf("config file = %q, want %q", p.Metadata.ConfigFile, want)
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

// The same config always gives the same plan, byte for byte (apart from the
// generation time): saved plans and `--format commands` are reproducible.
func TestGenerate_Deterministic(t *testing.T) {
	cfg := examples.Load(t, examples.Hierarchy)
	render := func() string {
		p, err := NewGenerator(cfg).Generate()
		if err != nil {
			t.Fatal(err)
		}
		p.Metadata.Generated = time.Time{}
		var buf strings.Builder
		if err := NewFormatter(p, &buf).Format("yaml"); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	first := render()
	for i := 0; i < 20; i++ {
		if got := render(); got != first {
			t.Fatalf("run %d produced another plan:\n%s\nfirst:\n%s", i, got, first)
		}
	}
}
