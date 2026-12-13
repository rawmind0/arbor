package version

import (
	"slices"
	"strings"
	"testing"

	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/test/examples"
	"github.com/rawmind0/arbor/test/testutil"
)

// The version check needs git history, so every scenario runs on a copy of a
// real example in a temp repository (examples.Repo): committed on "master",
// with a "feature" branch on top, the way a pull request looks.

// bumps runs the check and returns the required updates as sorted
// "image old→new" strings.
func bumps(t *testing.T, cfg *config.Config) []string {
	t.Helper()
	result := mustValidate(t, cfg)
	if len(result.Errors) > 0 {
		t.Fatalf("Validate errors: %v", result.Errors)
	}
	var out []string
	for _, u := range result.UpdatesRequired {
		out = append(out, u.ImageName+" "+u.OldVersion+"→"+u.NewVersion)
	}
	slices.Sort(out)
	return out
}

func wantBumps(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("bumps = %v, want %v", got, want)
	}
}

func mustValidate(t *testing.T, cfg *config.Config) *ValidationResult {
	t.Helper()
	result, err := NewValidator(cfg).Validate()
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return result
}

// fix runs `validate --fix`: validate, then apply.
func fix(t *testing.T, useCase string) {
	t.Helper()
	cfg := examples.LoadRepo(t, useCase)
	if err := NewValidator(cfg).Apply(mustValidate(t, cfg)); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}

// A changed Dockerfile needs a bump of every image built from it (nodejs22
// shares Dockerfile.nodejs), cascading to their children only.
func TestCheck_CascadesToChildren(t *testing.T) {
	r := examples.Repo(t, "hierarchy")
	r.Append(examples.Dockerfile("hierarchy", "nodejs"), "RUN echo changed\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "hierarchy")),
		"ubuntu_nodejs 20.0.2→20.0.3", "ubuntu_nodejs22 22.0.1→22.0.2", "ubuntu_nodejs_frontend 1.0.2→1.0.3", "ubuntu_nodejs_backend 1.0.2→1.0.3")
}

// A change in an image's Dockerfile folder needs a bump, like a change to its
// Dockerfile (see config.ChangedImages; the folder cases are covered with
// --changed-only, which uses the same rule).
func TestCheck_DockerfileFolderChanged(t *testing.T) {
	r := examples.Repo(t, "hierarchy", "podman")
	r.Append("examples/hierarchy/src/frontend/static/index.html", "<p>changed</p>\n")
	r.Write("examples/hierarchy/src/api/README", "notes\n")
	result := mustValidate(t, examples.LoadRepo(t, "hierarchy"))
	wantBumps(t, bumps(t, examples.LoadRepo(t, "hierarchy")), "ubuntu_nodejs_frontend 1.0.2→1.0.3", "ubuntu_api 1.0.1→1.0.2")
	if got := result.UpdatesRequired["main/ubuntu_nodejs_frontend"].Reason; got !=
		"examples/hierarchy/src/frontend/static/index.html (in its Dockerfile folder) has been modified" {
		t.Errorf("frontend reason = %q", got)
	}

	// podman bumps minor (version_increment: minor) and keeps the "v" prefix.
	r.Write("examples/podman/src/app/util.py", "VALUE = 1\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "podman")), "alpine_python_app v1.1.0→v1.2.0")

	// A shared file mentioned by Dockerfile.ubuntu: ubuntu and all its children.
	r.Git("checkout", "-q", "--", ".")
	r.Git("clean", "-qfd")
	r.Append("examples/hierarchy/src/conf/apt.conf", "# changed\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "hierarchy")),
		"ubuntu 22.04.2→22.04.3", "ubuntu_nodejs 20.0.2→20.0.3", "ubuntu_nodejs22 22.0.1→22.0.2",
		"ubuntu_nodejs_frontend 1.0.2→1.0.3", "ubuntu_nodejs_backend 1.0.2→1.0.3", "ubuntu_golang 1.23.7→1.23.8",
		"ubuntu_golang_worker 1.0.2→1.0.3", "ubuntu_api 1.0.1→1.0.2")
}

func TestCheck_RootChangeCascadesToAll(t *testing.T) {
	r := examples.Repo(t, "hierarchy")
	r.Append(examples.Dockerfile("hierarchy", "ubuntu"), "RUN echo changed\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "hierarchy")),
		"ubuntu 22.04.2→22.04.3", "ubuntu_nodejs 20.0.2→20.0.3", "ubuntu_nodejs22 22.0.1→22.0.2",
		"ubuntu_nodejs_frontend 1.0.2→1.0.3", "ubuntu_nodejs_backend 1.0.2→1.0.3", "ubuntu_golang 1.23.7→1.23.8",
		"ubuntu_golang_worker 1.0.2→1.0.3", "ubuntu_api 1.0.1→1.0.2")
}

// Images from a --sources file are checked like the config file's own images.
func TestCheck_SourcesFilesAreChecked(t *testing.T) {
	r := examples.Repo(t, "multisource")
	r.Append(examples.Dockerfile("multisource", "api"), "RUN echo changed\n")      // services.yaml
	r.Append(examples.Dockerfile("multisource", "web-base"), "RUN echo changed\n") // config.yaml
	wantBumps(t, bumps(t, examples.LoadRepo(t, "multisource")),
		"api-base_api 1.0.2→1.0.3", "web-base 1.0.2→1.0.3", "web-base_site 1.0.2→1.0.3", "web-base_admin 1.0.2→1.0.3")
}

// --fix writes every bump into the file its image is defined in, changing only
// those version values; afterwards nothing more is requested.
func TestFix_OnlyVersionValuesChange(t *testing.T) {
	r := examples.Repo(t, "multisource")
	r.Append(examples.Dockerfile("multisource", "site"), "RUN echo changed\n")     // config.yaml
	r.Append(examples.Dockerfile("multisource", "api-base"), "RUN echo changed\n") // services.yaml
	mainBefore := r.Read("examples/multisource/config.yaml")
	servicesBefore := r.Read("examples/multisource/services.yaml")

	fix(t, "multisource")

	wantOnlyVersionsChanged(t, mainBefore, r.Read("examples/multisource/config.yaml"),
		"site:", "1.0.3")
	wantOnlyVersionsChanged(t, servicesBefore, r.Read("examples/multisource/services.yaml"),
		"api-base:", "1.0.3", "api:", "1.0.3", "worker:", "1.0.3")

	wantBumps(t, bumps(t, examples.LoadRepo(t, "multisource")))
}

// wantOnlyVersionsChanged checks after differs from before only in `version:`
// lines, exactly the expected ones: pairs of (the image key on the line above,
// the new version).
func wantOnlyVersionsChanged(t *testing.T, before, after string, pairs ...string) {
	t.Helper()
	b, a := strings.Split(before, "\n"), strings.Split(after, "\n")
	if len(a) != len(b) {
		t.Fatalf("line count changed: %d → %d", len(b), len(a))
	}
	var changed []string
	for i := range b {
		if a[i] == b[i] {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(b[i]), "version:") || i == 0 {
			t.Errorf("non-version line changed:\n- %s\n+ %s", b[i], a[i])
			continue
		}
		key := strings.Fields(b[i-1])[0]
		changed = append(changed, key+" "+strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(a[i]), "version:")))
	}
	var want []string
	for i := 0; i+1 < len(pairs); i += 2 {
		want = append(want, pairs[i]+" "+pairs[i+1])
	}
	if !slices.Equal(changed, want) {
		t.Errorf("changed versions = %q, want %q", changed, want)
	}
}

// Dockerfile changed in the first commit of a two-commit branch, never bumped.
func TestCheck_TwoCommitBranch_ChangeInFirstCommit(t *testing.T) {
	r := examples.Repo(t, "minimal")
	r.Append(examples.Dockerfile("minimal", "app"), "RUN echo changed\n")
	r.Commit("change app")
	r.Write("NOTES", "unrelated\n")
	r.Commit("unrelated")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal")), "base_app 1.0.2→1.0.3")
}

// Bump in the first commit, Dockerfile edit in the second: already bumped.
func TestCheck_TwoCommitBranch_BumpThenEdit(t *testing.T) {
	r := examples.Repo(t, "minimal")
	if err := config.UpdateVersions("examples/minimal/config.yaml", map[string]string{"base_app": "1.0.3"}); err != nil {
		t.Fatal(err)
	}
	r.Commit("bump app")
	r.Append(examples.Dockerfile("minimal", "app"), "RUN echo changed\n")
	r.Commit("change app")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal")))
}

func TestCheck_NewImageNeedsNoBump(t *testing.T) {
	r := examples.Repo(t, "minimal")
	r.Append("examples/minimal/config.yaml", "      extra:\n        version: 1.0.1\n")
	r.Write(examples.Dockerfile("minimal", "extra"), "ARG BASE\nFROM ${BASE}\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal")))
}

// On master the default base ref is HEAD itself: only uncommitted changes are
// checked. What a push brought in is checked from the commit before it
// (base_ref: CI's "before" commit), every pushed commit included: the merged
// branch bumped its versions, so nothing is requested; an unbumped change
// pushed with it is.
func TestCheck_DefaultBranchPush(t *testing.T) {
	r := examples.Repo(t, "minimal")
	r.Git("checkout", "-q", "master")
	before := r.Git("rev-parse", "HEAD")
	r.Git("checkout", "-q", "feature")
	r.Append(examples.Dockerfile("minimal", "app"), "RUN echo changed\n")
	fix(t, "minimal")
	r.Commit("change and bump app")
	r.Git("checkout", "-q", "master")
	r.Git("merge", "-q", "--ff-only", "feature")
	r.Append(examples.Dockerfile("minimal", "base"), "RUN echo hotfix\n")
	r.Commit("hotfix without bump")

	wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal"))) // nothing uncommitted
	cfg := examples.LoadRepo(t, "minimal")
	cfg.Config.BaseRef = before
	wantBumps(t, bumps(t, cfg), "base 1.0.2→1.0.3")
}

// On master, uncommitted changes are what is checked.
func TestCheck_DefaultBranchUncommitted(t *testing.T) {
	r := examples.Repo(t, "minimal")
	r.Git("checkout", "-q", "master")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal")))
	r.Append(examples.Dockerfile("minimal", "base"), "RUN echo changed\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal")), "base 1.0.2→1.0.3", "base_app 1.0.2→1.0.3")
}

// Default base ref: master, else main; neither → error until base_ref is set.
func TestCheck_BaseRefResolution(t *testing.T) {
	t.Run("main", func(t *testing.T) {
		r := testutil.NewRepo(t, "main")
		examples.CopyToRepo(r, "minimal")
		r.Commit("init")
		r.Git("checkout", "-q", "-b", "feature")
		r.Append(examples.Dockerfile("minimal", "app"), "RUN echo changed\n")
		wantBumps(t, bumps(t, examples.LoadRepo(t, "minimal")), "base_app 1.0.2→1.0.3")
	})
	t.Run("neither", func(t *testing.T) {
		r := testutil.NewRepo(t, "develop")
		examples.CopyToRepo(r, "minimal")
		r.Commit("init")
		r.Git("checkout", "-q", "-b", "feature")
		cfg := examples.LoadRepo(t, "minimal")
		if _, err := NewValidator(cfg).Validate(); err == nil || !strings.Contains(err.Error(), "base ref not found") {
			t.Fatalf("Validate() = %v, want a 'base ref not found' error", err)
		}
		cfg.Config.BaseRef = "develop"
		wantBumps(t, bumps(t, cfg))
	})
	t.Run("unknown", func(t *testing.T) {
		examples.Repo(t, "minimal")
		cfg := examples.LoadRepo(t, "minimal")
		cfg.Config.BaseRef = "nope"
		if _, err := NewValidator(cfg).Validate(); err == nil || !strings.Contains(err.Error(), `base ref "nope" not found`) {
			t.Fatalf("Validate() = %v, want a `base ref \"nope\" not found` error", err)
		}
	})
}

// The podman example sets version_increment: minor; the bump cascades as minor.
func TestCheck_MinorIncrement(t *testing.T) {
	r := examples.Repo(t, "podman")
	r.Append(examples.Dockerfile("podman", "python"), "RUN echo changed\n")
	wantBumps(t, bumps(t, examples.LoadRepo(t, "podman")), "alpine_python 3.13.0→3.14.0", "alpine_python_app v1.1.0→v1.2.0")
}

// Check is the plan/build gate: an error listing the bumps, nil when consistent.
func TestCheck_Gate(t *testing.T) {
	r := examples.Repo(t, "minimal")
	if err := NewValidator(examples.LoadRepo(t, "minimal")).Check(); err != nil {
		t.Fatalf("Check() = %v, want nil", err)
	}
	r.Append(examples.Dockerfile("minimal", "app"), "RUN echo changed\n")
	err := NewValidator(examples.LoadRepo(t, "minimal")).Check()
	if err == nil || !strings.Contains(err.Error(), "app: 1.0.2 → 1.0.3") ||
		!strings.Contains(err.Error(), "arbor validate --fix") {
		t.Fatalf("Check() = %v, want the app bump and a pointer to `arbor validate --fix`", err)
	}
}

// A change to an image's entry changes what is built under its tag, so it needs
// a bump like a Dockerfile change: base_image here (cascading to the child).
func TestCheck_EntryChangeNeedsBump(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	r.Replace("examples/minimal/config.yaml", "base_image: alpine:3.18", "base_image: alpine:3.19")
	result := mustValidate(t, examples.LoadRepo(t, examples.Minimal))
	wantBumps(t, bumps(t, examples.LoadRepo(t, examples.Minimal)), "base 1.0.2→1.0.3", "base_app 1.0.2→1.0.3")
	if got := result.UpdatesRequired["main/base"].Reason; got != "its base_image changed in examples/minimal/config.yaml" {
		t.Errorf("base reason = %q", got)
	}

	// Once fixed, the bumped versions are not a change that needs another bump.
	fix(t, examples.Minimal)
	wantBumps(t, bumps(t, examples.LoadRepo(t, examples.Minimal)))
}

// The same holds in a --sources file (args here).
func TestCheck_EntryChangeInSourcesFile(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Replace("examples/multisource/services.yaml", `GO_VERSION: "1.23.5"`, `GO_VERSION: "1.23.6"`)
	wantBumps(t, bumps(t, examples.LoadRepo(t, examples.MultiSource)),
		"api-base 1.0.2→1.0.3", "api-base_api 1.0.2→1.0.3", "api-base_worker 1.0.2→1.0.3")
}

// A global setting that changes the images (labels here) needs a bump of every
// image, in every source.
func TestCheck_GlobalSettingNeedsBump(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Replace("examples/multisource/config.yaml", "project: multisource-example", "project: renamed")
	result := mustValidate(t, examples.LoadRepo(t, examples.MultiSource))
	wantBumps(t, bumps(t, examples.LoadRepo(t, examples.MultiSource)),
		"web-base 1.0.2→1.0.3", "web-base_site 1.0.2→1.0.3", "web-base_admin 1.0.2→1.0.3",
		"api-base 1.0.2→1.0.3", "api-base_api 1.0.2→1.0.3", "api-base_worker 1.0.2→1.0.3")
	if got := result.UpdatesRequired["services/api-base"].Reason; got != "config.labels changed in examples/multisource/config.yaml" {
		t.Errorf("api-base reason = %q", got)
	}
}

// A config file without images (all of them in --sources files) is still
// where the global settings are: changing one bumps every image.
func TestCheck_GlobalSettingWithoutMainImages(t *testing.T) {
	r := testutil.NewRepo(t, "master")
	r.Write("config.yaml", "config:\n  architectures: [linux/amd64]\n  registry:\n    owner: test\n")
	r.Write("services.yaml", "images:\n  api:\n    version: 1.0.0\n    base_image: alpine:3.20\n")
	r.Write("src/Dockerfile.api", "ARG BASE\nFROM ${BASE}\n")
	r.Commit("init")
	r.Git("checkout", "-q", "-b", "feature")

	r.Replace("config.yaml", "[linux/amd64]", "[linux/amd64, linux/arm64]")
	wantBumps(t, bumps(t, examples.LoadFrom(t, "config.yaml", "services.yaml")), "api 1.0.0→1.0.1")
}

// Where images go (push, registry) and how arbor runs (task_timeout, workers)
// don't change what is in them: no bump.
func TestCheck_DeliveryAndCommandSettingsNeedNoBump(t *testing.T) {
	r := examples.Repo(t, examples.MultiArch)
	r.Replace("examples/multiarch/config.yaml", "push: true", "push: false")
	r.Replace("examples/multiarch/config.yaml", "owner: myorg", "owner: otherorg")
	r.Replace("examples/multiarch/config.yaml", "workers: 4", "workers: 8\n  task_timeout: 1h")
	wantBumps(t, bumps(t, examples.LoadRepo(t, examples.MultiArch)))
}

// Two images with the same key under different parents are different images
// (ubuntu_app, alpine_app): a change to their shared Dockerfile bumps each one
// from its own version, and --fix writes each bump to its own entry.
func TestFix_SameKeyUnderTwoParents(t *testing.T) {
	r := testutil.NewRepo(t, "master")
	r.Write("config.yaml", "config:\n  registry:\n    owner: test\n"+
		"images:\n"+
		"  ubuntu:\n    version: 1.0.1\n    base_image: ubuntu:22.04\n    images:\n      app:\n        version: 1.0.1\n"+
		"  alpine:\n    version: 1.0.1\n    base_image: alpine:3.20\n    images:\n      app:\n        version: 2.0.0\n")
	r.Write("src/Dockerfile.ubuntu", "ARG BASE\nFROM ${BASE}\n")
	r.Write("src/Dockerfile.alpine", "ARG BASE\nFROM ${BASE}\n")
	r.Write("src/Dockerfile.app", "ARG BASE\nFROM ${BASE}\n")
	r.Commit("init")
	r.Git("checkout", "-q", "-b", "feature")
	r.Append("src/Dockerfile.app", "RUN echo changed\n")

	cfg := examples.LoadFrom(t, "config.yaml")
	wantBumps(t, bumps(t, cfg), "ubuntu_app 1.0.1→1.0.2", "alpine_app 2.0.0→2.0.1")
	if err := NewValidator(cfg).Apply(mustValidate(t, cfg)); err != nil {
		t.Fatal(err)
	}
	want := "config:\n  registry:\n    owner: test\n" + "images:\n" +
		"  ubuntu:\n    version: 1.0.1\n    base_image: ubuntu:22.04\n    images:\n      app:\n        version: 1.0.2\n" +
		"  alpine:\n    version: 1.0.1\n    base_image: alpine:3.20\n    images:\n      app:\n        version: 2.0.1\n"
	if got := r.Read("config.yaml"); got != want {
		t.Errorf("config after --fix:\n%s\nwant:\n%s", got, want)
	}
	wantBumps(t, bumps(t, examples.LoadFrom(t, "config.yaml")))
}

// A parent bumped by hand passes the bump on to its children, exactly like a
// bump this check proposes: they are built FROM its new version.
func TestCheck_ParentBumpedByHandCascades(t *testing.T) {
	bumpByHand := func(t *testing.T, versions map[string]string) {
		t.Helper()
		if err := config.UpdateVersions("examples/hierarchy/config.yaml", versions); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("changed and bumped by hand", func(t *testing.T) {
		r := examples.Repo(t, examples.Hierarchy)
		r.Append(examples.Dockerfile(examples.Hierarchy, "golang"), "RUN echo changed\n")
		bumpByHand(t, map[string]string{"ubuntu_golang": "1.23.8"})
		wantBumps(t, bumps(t, examples.LoadRepo(t, examples.Hierarchy)), "ubuntu_golang_worker 1.0.2→1.0.3")
	})

	t.Run("only the version changed", func(t *testing.T) {
		examples.Repo(t, examples.Hierarchy)
		bumpByHand(t, map[string]string{"ubuntu_golang": "1.23.8"})
		wantBumps(t, bumps(t, examples.LoadRepo(t, examples.Hierarchy)), "ubuntu_golang_worker 1.0.2→1.0.3")
	})

	t.Run("down the whole tree", func(t *testing.T) {
		examples.Repo(t, examples.Hierarchy)
		bumpByHand(t, map[string]string{"ubuntu": "22.04.3"})
		wantBumps(t, bumps(t, examples.LoadRepo(t, examples.Hierarchy)),
			"ubuntu_nodejs 20.0.2→20.0.3", "ubuntu_nodejs_frontend 1.0.2→1.0.3", "ubuntu_nodejs_backend 1.0.2→1.0.3",
			"ubuntu_nodejs22 22.0.1→22.0.2", "ubuntu_golang 1.23.7→1.23.8", "ubuntu_golang_worker 1.0.2→1.0.3",
			"ubuntu_api 1.0.1→1.0.2")
	})

	t.Run("parent and child bumped by hand", func(t *testing.T) {
		examples.Repo(t, examples.Hierarchy)
		bumpByHand(t, map[string]string{"ubuntu_golang": "1.23.8", "ubuntu_golang_worker": "1.0.3"})
		wantBumps(t, bumps(t, examples.LoadRepo(t, examples.Hierarchy)))
	})

	// --fix writes the children's bumps, keeping the parent's hand-set version;
	// then all is consistent.
	t.Run("fixed", func(t *testing.T) {
		examples.Repo(t, examples.Hierarchy)
		bumpByHand(t, map[string]string{"ubuntu_golang": "1.23.8"})
		fix(t, examples.Hierarchy)
		cfg := examples.LoadRepo(t, examples.Hierarchy)
		golang := cfg.Sources[config.MainSource].Images["ubuntu"].Images["golang"]
		if golang.Version != "1.23.8" || golang.Images["worker"].Version != "1.0.3" {
			t.Errorf("versions after --fix: golang %s, worker %s; want 1.23.8, 1.0.3", golang.Version, golang.Images["worker"].Version)
		}
		wantBumps(t, bumps(t, cfg))
	})
}

// The same in a --sources file: its parent bumped by hand passes the bump on.
func TestCheck_ParentBumpedByHandInSourcesFile(t *testing.T) {
	examples.Repo(t, examples.MultiSource)
	if err := config.UpdateVersions("examples/multisource/services.yaml", map[string]string{"api-base": "1.0.3"}); err != nil {
		t.Fatal(err)
	}
	wantBumps(t, bumps(t, examples.LoadRepo(t, examples.MultiSource)), "api-base_api 1.0.2→1.0.3", "api-base_worker 1.0.2→1.0.3")
}
