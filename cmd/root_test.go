package cmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rawmind0/arbor/test/examples"
)

// The commands are tested the way a user runs them: the real command tree with
// real arguments (arbor), on copies of the examples in a temp git repository
// (examples.Repo). How plans are built is asserted in detail in
// test/integration; these tests cover what the CLI adds: flags, output, exit.

// arbor runs the CLI with args, as a fresh process would (a new command
// tree, so no flag carries over from another run), and returns everything it
// printed (stdout, stderr) and its error.
func arbor(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	root := newRootCmd()
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&out)
	err := root.Execute()
	return out.String(), err
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := arbor(t, args...)
	if err != nil {
		t.Fatalf("arbor %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func mustFail(t *testing.T, wantErr string, args ...string) string {
	t.Helper()
	out, err := arbor(t, args...)
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("arbor %s: error = %v, want one containing %q\n%s", strings.Join(args, " "), err, wantErr, out)
	}
	return out
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output does not contain %q:\n%s", w, out)
		}
	}
}

func excludes(t *testing.T, out string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(out, u) {
			t.Errorf("output contains %q:\n%s", u, out)
		}
	}
}

var (
	minimal     = filepath.Join("examples", examples.Minimal, "config.yaml")
	multiArch   = filepath.Join("examples", examples.MultiArch, "config.yaml")
	multiSource = filepath.Join("examples", examples.MultiSource, "config.yaml")
	services    = filepath.Join("examples", examples.MultiSource, "services.yaml")
)

func TestRoot(t *testing.T) {
	contains(t, mustRun(t), "Available Commands:", "validate", "plan", "build")
	contains(t, mustRun(t, "--help"), "Usage:")
	mustFail(t, `unknown command "invalid"`, "invalid")
}

// validate reports the required bumps and fails; --fix writes them; afterwards all is
// consistent.
func TestValidate_VersionFlow(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	contains(t, mustRun(t, "validate", "--config", minimal),
		"✓ Configuration is valid", "✓ All versions are consistent")

	r.Append(examples.Dockerfile(examples.Minimal, "app"), "RUN echo changed\n")
	before := r.Read(minimal)
	contains(t, mustFail(t, "1 version update(s) required; run `arbor validate --fix`", "validate", "--config", minimal),
		"base_app: 1.0.2 → 1.0.3")
	if r.Read(minimal) != before {
		t.Fatal("validate without --fix changed the config")
	}

	mustRun(t, "validate", "--config", minimal, "--fix")
	contains(t, r.Read(minimal), "version: 1.0.3")
	contains(t, mustRun(t, "validate", "--config", minimal), "✓ All versions are consistent")
}

// --sources files are loaded and their images checked too.
func TestValidate_Sources(t *testing.T) {
	r := examples.Repo(t, examples.MultiSource)
	r.Append(examples.Dockerfile(examples.MultiSource, "api"), "RUN echo changed\n")
	contains(t, mustFail(t, "version update(s) required", "validate", "--config", multiSource, "--sources", services), "api-base_api: 1.0.2 → 1.0.3")
	excludes(t, mustRun(t, "validate", "--config", multiSource), "api-base_api:")
}

func TestValidate_Errors(t *testing.T) {
	examples.Repo(t, examples.Minimal)
	mustFail(t, `base ref "no-such-ref" not found`, "validate", "--config", minimal, "--base-ref", "no-such-ref")
	mustFail(t, "failed to load config", "validate", "--config", "missing.yaml")

	examples.Write(t, map[string]string{
		"malformed.yaml": "config:\n  invalid: [\n",
		"config.yaml": "config:\n  registry:\n    owner: test\nimages:\n  base:\n    version: 1.0.1\n    base_image: alpine:3.18\n" +
			"    images:\n      app:\n        version: 1.0.1\n",
		"src/Dockerfile.base": "ARG BASE\nFROM ${BASE}\n",
		"src/Dockerfile.app":  "FROM alpine:3.18\n",
	})
	mustFail(t, "failed to load config", "validate", "--config", "malformed.yaml")
	mustFail(t, `image "base_app" (src/Dockerfile.app): first instruction must be `+"`ARG BASE`", "validate", "--config", "config.yaml")
}

// plan builds each Dockerfile in place with BASE set to the parent's tag, and
// labels every image with the commit it is built from (-dirty once the working
// tree has uncommitted changes).
func TestPlan_Commands(t *testing.T) {
	repo := examples.Repo(t, examples.Minimal)
	out := mustRun(t, "plan", "--config", minimal, "--format", "commands")
	contains(t, out,
		"-t acme/base:1.0.2 --load -f examples/minimal/src/Dockerfile.base --build-arg BASE=alpine:3.18",
		"-t acme/base_app:1.0.2 --load -f examples/minimal/src/Dockerfile.app --build-arg BASE=acme/base:1.0.2")
	revision := "--label org.opencontainers.image.revision=" + repo.Git("rev-parse", "HEAD")
	if n := strings.Count(out, revision+" "); n != 2 {
		t.Errorf("want %q on both images, found %d times:\n%s", revision, n, out)
	}
	excludes(t, out, "build.date")

	repo.Append(examples.Dockerfile(examples.Minimal, "app"), "# edit\n")
	out = mustRun(t, "plan", "--config", minimal, "--format", "commands", "--skip-version-check")
	if n := strings.Count(out, revision+"-dirty "); n != 2 {
		t.Errorf("want %q on both images, found %d times:\n%s", revision+"-dirty", n, out)
	}
}

// plan refuses a missing bump (without the usage text) unless the check is
// skipped.
func TestPlan_VersionGate(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	r.Append(examples.Dockerfile(examples.Minimal, "app"), "RUN echo changed\n")
	out := mustFail(t, "version updates required", "plan", "--config", minimal)
	contains(t, out, "base_app: 1.0.2 → 1.0.3", "arbor validate --fix")
	excludes(t, out, "Usage:")
	mustRun(t, "plan", "--config", minimal, "--skip-version-check")
}

// --changed-only plans the changed image and its dependents; the unchanged
// parent it builds FROM is built only if it is not available.
func TestPlan_ChangedOnly(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	r.Append(examples.Dockerfile(examples.Minimal, "app"), "RUN echo changed\n")
	mustRun(t, "validate", "--config", minimal, "--fix")
	out := mustRun(t, "plan", "--config", minimal, "--changed-only", "--format", "commands")
	contains(t, out, "-t acme/base_app:1.0.3", "# acme/base:1.0.2 is unchanged: built only if it is not available\n"+
		"if ! (docker image inspect acme/base:1.0.2 >/dev/null 2>&1 || docker buildx imagetools inspect acme/base:1.0.2 >/dev/null 2>&1); then\n")
	if strings.Contains(out, "if ! (docker image inspect acme/base_app") {
		t.Errorf("the changed image is conditional:\n%s", out)
	}
	contains(t, mustRun(t, "plan", "--config", minimal, "--changed-only"),
		"Only if not available: docker image inspect acme/base:1.0.2")

	// A branch whose commits touch no image has nothing to build.
	r.Git("checkout", "-q", "--", ".")
	r.Write("NOTES", "unrelated\n")
	r.Commit("unrelated")
	contains(t, mustRun(t, "plan", "--config", minimal, "--changed-only"), "No changed images detected")
}

func TestPlan_Sources(t *testing.T) {
	examples.Repo(t, examples.MultiSource)
	contains(t, mustRun(t, "plan", "--config", multiSource, "--sources", services, "--format", "commands"),
		"-t acme/web-base_site:", "-t acme/api-base_api:", "--build-arg BASE=acme/api-base:1.0.2")
	excludes(t, mustRun(t, "plan", "--config", multiSource, "--format", "commands"), "-t acme/api-base_api:")
}

// --push=false overrides the file's push: true: images are loaded locally
// instead of pushed. The registry login stays: a build may pull a parent.
func TestPlan_Push(t *testing.T) {
	examples.Repo(t, examples.MultiArch)
	contains(t, mustRun(t, "plan", "--config", multiArch, "--format", "commands"), "--push", "docker login")
	out := mustRun(t, "plan", "--config", multiArch, "--format", "commands", "--push=false")
	contains(t, out, "--load", "docker login -u \"$REGISTRY_USERNAME\" --password-stdin registry.example.com")
	excludes(t, out, "--push")
}

// --sbom (or sbom: true) adds an SBOM attestation to docker builds; with
// podman/buildah it is rejected.
func TestPlan_SBOM(t *testing.T) {
	examples.Repo(t, examples.Minimal, examples.MultiArch, examples.Podman)
	contains(t, mustRun(t, "plan", "--config", multiArch, "--format", "commands"), "--push --sbom=true")
	excludes(t, mustRun(t, "plan", "--config", multiArch, "--format", "commands", "--sbom=false"), "--sbom")
	contains(t, mustRun(t, "plan", "--config", minimal, "--format", "commands", "--sbom"), "--load --sbom=true")
	mustFail(t, "sbom is only supported with the docker builder (builder: podman)",
		"plan", "--config", filepath.Join("examples", examples.Podman, "config.yaml"), "--sbom")
}

// A saved plan (YAML or JSON from the extension) is what build --plan runs.
func TestPlan_OutputAndBuildFromPlan(t *testing.T) {
	examples.Repo(t, examples.Minimal)
	for _, file := range []string{"plan.yaml", "plan.json"} {
		contains(t, mustRun(t, "plan", "--config", minimal, "--dry-run", "--output", file), "✓ Plan saved to "+file)
		contains(t, mustRun(t, "build", "--plan", file), "All 2 images built successfully")
	}
	contains(t, readFile(t, "plan.json"), `"metadata": {`)
	mustFail(t, "unsupported format: graph", "plan", "--config", minimal, "--output", "plan.txt", "--format", "graph")
}

func TestBuild_DryRun(t *testing.T) {
	examples.Repo(t, examples.Minimal, examples.MultiArch)
	contains(t, mustRun(t, "build", "--config", minimal, "--dry-run"), "All 2 images built successfully")
	// Multi-arch images build without push too (kept in the local image store).
	contains(t, mustRun(t, "build", "--config", multiArch, "--dry-run", "--push=false"),
		"All 5 images built successfully")
}

// A wrong flag shows the usage; a failing command only its error.
func TestErrorsWithoutUsage(t *testing.T) {
	contains(t, mustFail(t, "unknown flag: --no-such-flag", "plan", "--no-such-flag"), "Usage:")
	examples.Write(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\nimages:\n  app:\n    version: 1.0.0\n    base_image: alpine:3.18\n",
	})
	excludes(t, mustFail(t, `image "app"`, "plan", "--config", "config.yaml"), "Usage:")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// build reports every image: built, failed (with its last output lines), or
// not built because its parent was not built.
func TestBuild_ReportsFailedAndSkipped(t *testing.T) {
	examples.Write(t, map[string]string{
		"plan.yaml": `metadata:
  version: "2"
  builder: docker
  workers: 2
queues:
  - id: main
    batches:
      - tasks: [o/bad:1, o/good:1]
      - tasks: [o/bad-child:1]
    commands:
      - {id: bad, image_name: bad, image_tag: o/bad:1, dockerfile_path: D, steps: [{args: [sh, -c, "echo broken step; exit 3"]}]}
      - {id: good, image_name: good, image_tag: o/good:1, dockerfile_path: D, steps: [{args: ["true"]}]}
      - {id: bad-child, image_name: bad-child, image_tag: o/bad-child:1, depends_on: o/bad:1, dockerfile_path: D, steps: [{args: ["true"]}]}
`,
	})
	out := mustFail(t, "o/bad:1: exit status 3", "build", "--plan", "plan.yaml")
	contains(t, out,
		"✓ Built 1/3 images", "✓ o/good:1",
		"❌ Failed 1 images", "✗ o/bad:1: exit status 3", "broken step",
		"⊘ Not built 1 images", "⊘ o/bad-child:1: not built: its parent o/bad:1 was not built")
}

// plan refuses a changed entry without a bump: rebuilding it would put
// different content under the published tag.
func TestPlan_EntryChangeNeedsBump(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	r.Replace(minimal, "base_image: alpine:3.18", "base_image: alpine:3.19")
	contains(t, mustFail(t, "version updates required", "plan", "--config", minimal),
		"base: 1.0.2 → 1.0.3 (its base_image changed in examples/minimal/config.yaml)",
		"base_app: 1.0.2 → 1.0.3 (Parent image 'base' version was updated)")
}

// A config works from any working directory: dockerfiles is relative to the
// config file, and changes are measured relative to the working directory, so
// running inside the example's folder detects the same changes as from the
// repository root.
func TestCommands_FromSubdirectory(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	r.Append(examples.Dockerfile(examples.Minimal, "app"), "RUN echo changed\n")
	t.Chdir(filepath.Join(r.Dir, "examples", examples.Minimal))

	contains(t, mustFail(t, "1 version update(s) required", "validate", "--config", "config.yaml"), "base_app: 1.0.2 → 1.0.3")
	mustRun(t, "validate", "--config", "config.yaml", "--fix")
	out := mustRun(t, "plan", "--config", "config.yaml", "--changed-only", "--format", "commands")
	contains(t, out, "-t acme/base_app:1.0.3 --load -f src/Dockerfile.app", "# acme/base:1.0.2 is unchanged: built only if it is not available\n"+
		"if ! (docker image inspect acme/base:1.0.2 >/dev/null 2>&1 || docker buildx imagetools inspect acme/base:1.0.2 >/dev/null 2>&1); then\n")
}

// From another directory the paths are relative to it, so the commands run as
// printed.
func TestPlan_ConfigElsewhere(t *testing.T) {
	r := examples.Repo(t, examples.Minimal)
	t.Chdir(filepath.Join(r.Dir, "examples"))
	contains(t, mustRun(t, "plan", "--config", "minimal/config.yaml", "--format", "commands"),
		"-f minimal/src/Dockerfile.base --build-arg BASE=alpine:3.18", "minimal/src\n")
}

func TestVersion(t *testing.T) {
	SetVersion("1.2.3", "abc123", "2026-01-02")
	t.Cleanup(func() { SetVersion("dev", "", "") })
	want := "arbor 1.2.3 (commit abc123, built 2026-01-02, " + runtime.GOOS + "/" + runtime.GOARCH + ")"
	contains(t, mustRun(t, "version"), want)
	contains(t, mustRun(t, "--version"), "1.2.3 (commit abc123")
}

// --plan runs the saved plan as generated: only --workers and --task-timeout
// apply; the flags that shape a generated plan are refused, not ignored.
func TestBuild_FromPlanFlags(t *testing.T) {
	examples.Repo(t, examples.Minimal, examples.MultiArch)
	mustRun(t, "plan", "--config", minimal, "--dry-run", "--output", "plan.yaml")
	for _, flag := range [][]string{{"--push"}, {"--changed-only"}, {"--config", minimal}, {"--sources", "x.yaml"}, {"--dry-run"}} {
		args := append([]string{"build", "--plan", "plan.yaml"}, flag...)
		mustFail(t, "--plan runs a saved plan as generated: "+flag[0]+" only apply when generating one", args...)
	}
	contains(t, mustRun(t, "build", "--plan", "plan.yaml", "--workers", "1"), "All 2 images built successfully")
	// Flags don't carry over between runs: the same flag set twice in one
	// process is set only where given.
	mustRun(t, "build", "--plan", "plan.yaml")
	mustFail(t, `invalid --task-timeout "soon"`, "build", "--plan", "plan.yaml", "--task-timeout", "soon")

	// --task-timeout limits the saved plan's builds.
	examples.Write(t, map[string]string{
		"slow.yaml": "metadata:\n  version: \"2\"\n  builder: docker\n  workers: 1\nqueues:\n  - id: main\n" +
			"    batches: [{tasks: [o/slow:1]}]\n" +
			"    commands:\n      - {id: slow, image_name: slow, image_tag: o/slow:1, dockerfile_path: D, steps: [{args: [sleep, \"5\"]}]}\n",
	})
	mustFail(t, "timed out after 200ms", "build", "--plan", "slow.yaml", "--task-timeout", "200ms")
}

// A saved dry-run plan builds nothing, so running it needs no docker daemon
// (not even for a multi-arch plan, which a real run checks the image store for).
func TestBuild_DryRunPlanNeedsNoDocker(t *testing.T) {
	examples.Repo(t, examples.MultiArch)
	// PATH holds only what a dry run uses: no docker to probe.
	bin := t.TempDir()
	for _, tool := range []string{"git", "sh", "sleep"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not available", tool)
		}
		if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	mustRun(t, "plan", "--config", multiArch, "--dry-run", "--push=false", "--output", "plan.yaml")
	contains(t, readFile(t, "plan.yaml"), "dry_run: true")
	contains(t, mustRun(t, "build", "--plan", "plan.yaml"), "All 5 images built successfully")
}

// build reports the conditional parents that were already available apart
// from the images it built.
func TestBuild_ReportsAvailableParents(t *testing.T) {
	examples.Write(t, map[string]string{
		"plan.yaml": "metadata:\n  version: \"2\"\n  builder: docker\n  workers: 1\nqueues:\n  - id: main\n" +
			"    batches: [{tasks: [o/base:1]}, {tasks: [o/app:1]}]\n    commands:\n" +
			"      - {id: base, image_name: base, image_tag: o/base:1, dockerfile_path: D, only_if_missing: [{args: [\"true\"]}], steps: [{args: [\"false\"]}]}\n" +
			"      - {id: app, image_name: app, image_tag: o/app:1, depends_on: o/base:1, dockerfile_path: D, steps: [{args: [\"true\"]}]}\n",
	})
	contains(t, mustRun(t, "build", "--plan", "plan.yaml"),
		"↷ Already available, not built: 1 images (needed by the changed ones)", "↷ o/base:1", "✓ o/app:1",
		"All 1 images built successfully, 1 already available")
}
