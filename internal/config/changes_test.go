package config_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/test/examples"
	"github.com/rawmind0/arbor/test/testutil"
)

// --changed-only marks images from every source, measured like the version
// check (see git ChangedSince). Scenarios run on a copy of an example in a temp
// repository (examples.Repo): committed on master, a feature branch on top.

// changed runs change detection like `plan --changed-only` and returns the
// sorted names of the images it marked.
func changed(t *testing.T, useCase, baseRef string) []string {
	t.Helper()
	cfg := examples.LoadRepo(t, useCase)
	cfg.Config.BaseRef = baseRef
	if err := config.NewChangeDetector(cfg, ".").DetectChanges(); err != nil {
		t.Fatalf("DetectChanges: %v", err)
	}
	var names []string
	var walk func(images map[string]*config.ImageConfig)
	walk = func(images map[string]*config.ImageConfig) {
		for _, img := range images {
			if img.Changed {
				names = append(names, img.Name)
			}
			walk(img.Images)
		}
	}
	for _, id := range cfg.SourceIDs() {
		walk(cfg.Sources[id].Images)
	}
	slices.Sort(names)
	return names
}

func want(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("changed = %v, want %v", got, want)
	}
}

func TestChangedOnly_DockerfileInSourcesFile(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Append(examples.Dockerfile(examples.MultiSource, "api"), "RUN echo changed\n")
	// Only the image itself is marked; its dependents are added by the plan.
	want(t, changed(t, examples.MultiSource, ""), "api-base_api")
}

// The reported case: a Dockerfile change plus its `--fix` bumps rebuilds the
// changed image and its children, not every image of the config file.
func TestChangedOnly_DockerfileChangeWithBumps(t *testing.T) {
	r := examples.Repo(t, examples.Hierarchy)
	r.Append(examples.Dockerfile(examples.Hierarchy, "nodejs"), "RUN echo changed\n")
	if err := config.UpdateVersions("examples/hierarchy/config.yaml",
		map[string]string{"ubuntu_nodejs": "20.0.3", "ubuntu_nodejs22": "22.0.2",
			"ubuntu_nodejs_frontend": "1.0.3", "ubuntu_nodejs_backend": "1.0.3"}); err != nil {
		t.Fatal(err)
	}
	r.Commit("change nodejs and bump")
	// nodejs22 is built from the same Dockerfile.
	want(t, changed(t, examples.Hierarchy, ""),
		"ubuntu_nodejs", "ubuntu_nodejs22", "ubuntu_nodejs_frontend", "ubuntu_nodejs_backend")
}

// A change belongs to its closest Dockerfile folder (see ChangedImages):
//   - a folder with one Dockerfile (api/, frontend/): any file in it, or below
//     it, changes that image, and nothing in the folders above
//   - a folder with several Dockerfiles (src/): only the images whose
//     Dockerfile mentions the file (Dockerfile.ubuntu: conf/apt.conf)
//   - a file outside every Dockerfile folder changes nothing
func TestChangedOnly_DockerfileFolder(t *testing.T) {
	r := examples.Repo(t, examples.Hierarchy)
	reset := func() {
		r.Git("checkout", "-q", "--", ".")
		r.Git("clean", "-qfd")
	}
	for _, tt := range []struct {
		file string
		want []string
	}{
		{"examples/hierarchy/src/api/main.go", []string{"ubuntu_api"}},
		{"examples/hierarchy/src/api/README", []string{"ubuntu_api"}},                          // not copied, still its folder
		{"examples/hierarchy/src/frontend/static/new.css", []string{"ubuntu_nodejs_frontend"}}, // untracked, below its folder
		{"examples/hierarchy/src/conf/apt.conf", []string{"ubuntu"}},                           // shared folder, mentioned
		{"examples/hierarchy/src/conf/other.conf", nil},                                        // shared folder, not mentioned
		{"examples/hierarchy/src/NOTES", nil},                                                  // shared folder, not mentioned
		{"examples/hierarchy/NOTES", nil},                                                      // no Dockerfile folder
	} {
		t.Run(tt.file, func(t *testing.T) {
			reset()
			r.Write(tt.file, "changed\n")
			want(t, changed(t, examples.Hierarchy, ""), tt.want...)
		})
	}
}

// In a folder with several Dockerfiles, a Dockerfile mentions a file by its
// path or by one of its parent folders (COPY conf/ ...), as a whole path.
func TestChangedImages_SharedFolderMentions(t *testing.T) {
	cfg := examples.Files(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\nimages:\n" +
			"  a:\n    version: 1.0.0\n    base_image: alpine:3.20\n" +
			"  b:\n    version: 1.0.0\n    base_image: alpine:3.20\n" +
			"  c:\n    version: 1.0.0\n    base_image: alpine:3.20\n",
		"src/Dockerfile.a": "ARG BASE\nFROM ${BASE}\nCOPY conf/ /etc/app/\n",
		"src/Dockerfile.b": "ARG BASE\nFROM ${BASE}\nCOPY myconf/ /etc/app/\n",
		"src/Dockerfile.c": "ARG BASE\nFROM ${BASE}\nCOPY [\"./conf/app.yaml\", \"/app.yaml\"]\n",
	})
	for file, want := range map[string][]string{
		"src/conf/app.yaml":   {"a", "c"}, // a: its folder; c: the file itself
		"src/conf/other.yaml": {"a"},
		"src/conf/sub/x.yaml": {"a"}, // a parent folder two levels up
		"src/conf.yaml":       nil,   // conf is not conf.yaml
		"src/myconf/x.yaml":   {"b"},
		"src/Dockerfile.b":    {"b"},
		"src/README":          nil,
	} {
		var got []string
		for img := range cfg.ChangedImages([]string{file}) {
			got = append(got, img.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("ChangedImages(%s) = %v, want %v", file, got, want)
		}
	}
}

// Inside a git worktree (.git is a file) changes are detected as usual, not
// treated as "no git" (which rebuilds everything).
func TestChangedOnly_InWorktree(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	worktree := filepath.Join(t.TempDir(), "wt")
	r.Git("worktree", "add", "-q", "-b", "wt", worktree)
	t.Chdir(worktree)
	testutil.WriteFile(t, examples.Dockerfile(examples.MultiSource, "site"), "ARG BASE\nFROM ${BASE}\nRUN echo changed\n")
	want(t, changed(t, examples.MultiSource, ""), "web-base_site")
}

// Comments and formatting are not changes.
func TestChangedOnly_CommentsOnly(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Append("examples/multisource/config.yaml", "# touched\n")
	r.Append("examples/multisource/services.yaml", "# touched\n")
	want(t, changed(t, examples.MultiSource, ""))
}

// A version bump in a --sources file marks only the bumped image.
func TestChangedOnly_VersionBumpInSourcesFile(t *testing.T) {
	examples.Repo(t, examples.MultiSource)
	if err := config.UpdateVersions("examples/multisource/services.yaml", map[string]string{"api-base_api": "1.0.3"}); err != nil {
		t.Fatal(err)
	}
	want(t, changed(t, examples.MultiSource, ""), "api-base_api")
}

// Any other field of an image entry counts too (args here).
func TestChangedOnly_ImageArgsChanged(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Replace("examples/multisource/services.yaml", `GO_VERSION: "1.23.5"`, `GO_VERSION: "1.23.6"`)
	want(t, changed(t, examples.MultiSource, ""), "api-base")
}

// A global setting that affects the builds marks every image, in every source.
func TestChangedOnly_GlobalSettingChanged(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Replace("examples/multisource/config.yaml", "project: multisource-example", "project: renamed")
	want(t, changed(t, examples.MultiSource, ""),
		"web-base", "web-base_site", "web-base_admin", "api-base", "api-base_api", "api-base_worker")
}

// Command defaults (workers, base_ref, ...) don't change what is built.
func TestChangedOnly_CommandDefaultChanged(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Replace("examples/multisource/config.yaml", "workers: 4", "workers: 8")
	want(t, changed(t, examples.MultiSource, ""))
}

// A --sources file that didn't exist at the base: all its images are new.
func TestChangedOnly_NewSourcesFile(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Write("examples/multisource/extra.yaml",
		"images:\n  extra:\n    version: 1.0.1\n    base_image: ubuntu:22.04\n    dockerfile: Dockerfile.api-base\n")
	want(t, changed(t, examples.MultiSource, ""), "extra")
}

// Moving an image under another parent makes it another image (its name, so
// its tag, and its BASE change): the moved one is new and builds.
func TestChangedOnly_ImageMoved(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Replace("examples/multisource/config.yaml",
		"    images:\n      site:            # FROM web-base\n        version: 1.0.2\n      admin:           # FROM web-base\n        version: 1.0.2",
		"    images:\n      site:            # FROM web-base\n        version: 1.0.2\n        images:\n          admin:\n            version: 1.0.2")
	want(t, changed(t, examples.MultiSource, ""), "web-base_site_admin")
}

// Every commit on the branch counts; --base-ref HEAD~1 narrows to the last.
func TestChangedOnly_MultiCommitBranch(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Append(examples.Dockerfile(examples.MultiSource, "site"), "RUN echo one\n")
	r.Commit("change site")
	r.Append(examples.Dockerfile(examples.MultiSource, "worker"), "RUN echo two\n")
	r.Commit("change worker")
	want(t, changed(t, examples.MultiSource, ""), "web-base_site", "api-base_worker")
	want(t, changed(t, examples.MultiSource, "HEAD~1"), "api-base_worker")
}

// On master the default base ref is HEAD itself: nothing is changed until
// something is uncommitted. A push is measured from the commit before it,
// every pushed commit included (here a fast-forward of two).
func TestChangedOnly_DefaultBranchPush(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Git("checkout", "-q", "master")
	before := r.Git("rev-parse", "HEAD")
	r.Git("checkout", "-q", "feature")
	r.Append(examples.Dockerfile(examples.MultiSource, "admin"), "RUN echo one\n")
	r.Commit("change admin")
	r.Append(examples.Dockerfile(examples.MultiSource, "worker"), "RUN echo two\n")
	r.Commit("change worker")
	r.Git("checkout", "-q", "master")
	r.Git("merge", "-q", "--ff-only", "feature")

	want(t, changed(t, examples.MultiSource, ""))
	want(t, changed(t, examples.MultiSource, before), "web-base_admin", "api-base_worker")
	r.Write("ci-output.log", "x\n") // a stray untracked file adds nothing, hides nothing
	want(t, changed(t, examples.MultiSource, before), "web-base_admin", "api-base_worker")
}

// Entries are compared by the text each value is written with, which is what
// the image gets (an arg is passed as written): 3.1 → 3.10 is a change, even
// though both are the same number; unquoting "20" is not, nor writing true as
// True. Aliases and merge keys are resolved: a change to a merged anchor
// changes the images that merge it.
func TestChangedOnly_EntryValuesAsWritten(t *testing.T) {
	const node = `NODE_VERSION: "20"`
	t.Run("unquoted", func(t *testing.T) {
		r := examples.Repo(t, examples.Hierarchy)
		r.Replace("examples/hierarchy/config.yaml", node, "NODE_VERSION: 20")
		want(t, changed(t, examples.Hierarchy, ""))
	})
	t.Run("same number, other text", func(t *testing.T) {
		r := examples.Repo(t, examples.Hierarchy)
		r.Git("checkout", "-q", "master")
		r.Replace("examples/hierarchy/config.yaml", node, "NODE_VERSION: 3.1")
		r.Commit("node 3.1")
		r.Git("checkout", "-q", "-B", "feature")
		r.Replace("examples/hierarchy/config.yaml", "NODE_VERSION: 3.1", "NODE_VERSION: 3.10")
		want(t, changed(t, examples.Hierarchy, ""), "ubuntu_nodejs")
	})
	t.Run("bool spelling", func(t *testing.T) {
		r := examples.Repo(t, examples.MultiArch)
		r.Replace("examples/multiarch/config.yaml", "push: true", "push: True")
		want(t, changed(t, examples.MultiArch, ""))
	})
	t.Run("merge keys", func(t *testing.T) {
		r := examples.Repo(t, examples.Hierarchy)
		r.Git("checkout", "-q", "master")
		r.Replace("examples/hierarchy/config.yaml", "        args:\n          "+node,
			"        args: &node\n          "+node)
		r.Replace("examples/hierarchy/config.yaml", "        args:\n          NODE_VERSION: \"22\"",
			"        args:\n          <<: *node")
		r.Commit("nodejs22 merges nodejs's args")
		r.Git("checkout", "-q", "-B", "feature")
		want(t, changed(t, examples.Hierarchy, ""))
		r.Replace("examples/hierarchy/config.yaml", node, `NODE_VERSION: "21"`)
		want(t, changed(t, examples.Hierarchy, ""), "ubuntu_nodejs", "ubuntu_nodejs22")
	})
}

// Where images go (push, registry) changes nothing in them, but --changed-only
// rebuilds them all to deliver them there.
func TestChangedOnly_DeliverySettingChanged(t *testing.T) {
	r := examples.Repo(t, examples.MultiArch)
	r.Replace("examples/multiarch/config.yaml", "owner: myorg", "owner: otherorg")
	want(t, changed(t, examples.MultiArch, ""),
		"ubuntu", "ubuntu_golang", "ubuntu_golang_app", "ubuntu_agent", "ubuntu_agent_agent-app")
}

// task_timeout only limits how long a build may run.
func TestChangedOnly_TaskTimeoutChanged(t *testing.T) {
	r := examples.Repo(t, examples.Podman)
	r.Replace("examples/podman/config.yaml", "task_timeout: 15m", "task_timeout: 1h")
	want(t, changed(t, examples.Podman, ""))
}

// A whole-folder or glob copy in a folder shared by several Dockerfiles can't
// be followed by change detection, so it is reported; the same copy in an
// image's own folder, or a copy from a stage, is fine.
func TestChangeDetectionWarnings(t *testing.T) {
	cfg := examples.Files(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\nimages:\n" +
			"  a:\n    version: 1.0.1\n  b:\n    version: 1.0.1\n  c:\n    version: 1.0.1\n  d:\n    version: 1.0.1\n" +
			"  own:\n    version: 1.0.1\n    dockerfile: own/Dockerfile\n",
		"src/Dockerfile.a":   "FROM alpine:3.20\nCOPY . /app/\n",
		"src/Dockerfile.b":   "FROM alpine:3.20\nCOPY --chown=1:1 [\"conf/*.yaml\", \"/etc/\"]\n",
		"src/Dockerfile.c":   "FROM alpine:3.20\nCOPY --from=builder /out/* /bin/\nCOPY conf/app.yaml /etc/\n",
		"src/Dockerfile.d":   "FROM alpine:3.20\nADD conf/ /etc/\n",
		"src/own/Dockerfile": "FROM alpine:3.20\nCOPY . /app/\n",
	})
	got := cfg.ChangeDetectionWarnings()
	want := []string{
		`image "a" (src/Dockerfile.a, line 2): COPY . in a folder shared by several Dockerfiles: changes to what it copies aren't detected; give the image its own folder (dockerfile: a/Dockerfile)`,
		`image "b" (src/Dockerfile.b, line 2): COPY conf/*.yaml in a folder shared by several Dockerfiles`,
	}
	if len(got) != len(want) {
		t.Fatalf("warnings = %q, want %d", got, len(want))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("warning %d = %q, want it to start with %q", i, got[i], want[i])
		}
	}
	for _, uc := range examples.All() {
		if w := examples.Load(t, uc).ChangeDetectionWarnings(); len(w) > 0 {
			t.Errorf("example %s warns: %q", uc, w)
		}
	}
}

// The changes are measured once per config: the version check and
// --changed-only of one run see the same files, even if the tree changes
// in between.
func TestChangedFiles_MeasuredOnce(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	r.Append(examples.Dockerfile(examples.Minimal, "app"), "RUN echo changed\n")
	cfg := examples.LoadRepo(t, examples.Minimal)
	_, first, err := cfg.ChangedFiles()
	if err != nil {
		t.Fatal(err)
	}
	r.Append(examples.Dockerfile(examples.Minimal, "base"), "RUN echo changed\n")
	_, again, _ := cfg.ChangedFiles()
	if !slices.Equal(first, again) || len(first) != 1 {
		t.Errorf("first = %v, again = %v: want the same single file", first, again)
	}
	cfg.Config.BaseRef = "HEAD"
	if _, files, _ := cfg.ChangedFiles(); len(files) != 2 {
		t.Errorf("after changing the base ref: %v, want it measured again", files)
	}
}
