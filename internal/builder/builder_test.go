package builder

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// line renders a step like the plan's commands script: its arguments joined
// by spaces, " || true" when its failure is ignored.
func line(s Step) string {
	l := strings.Join(s.Args, " ")
	if s.IgnoreError {
		l += " || true"
	}
	return l
}

func lines(steps []Step) []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = line(s)
	}
	return out
}

// Every builder builds single- and multi-arch images the same way: one build
// for all platforms, kept local without push and pushed with it.
//   - docker: a single `buildx build` with --load or --push.
//   - podman/buildah: drop the old local list (a failure is fine: there may be
//     none), build into it with --manifest (one --jobs per platform when
//     multi-arch), then `manifest push --all` with push.
//
// Without platforms (no architectures configured) there is no --platform (nor
// --jobs): the builder builds for its own platform.
func TestBuildSteps(t *testing.T) {
	const tag = "reg/owner/app:1.0.0"
	const common = "-f build/Dockerfile.app --build-arg BASE=reg/owner/base:1.0.0 --build-arg Z=1 --label a=1 --label b=2 ."
	single, multi := []string{"linux/amd64"}, []string{"linux/amd64", "linux/arm64"}
	type stepsCase struct {
		name      string
		builder   Builder
		platforms []string
		push      bool
		want      []string
	}
	tests := []stepsCase{
		{"docker single", NewDocker(), single, false, []string{
			"docker buildx build --platform linux/amd64 -t " + tag + " --load " + common}},
		{"docker single push", NewDocker(), single, true, []string{
			"docker buildx build --platform linux/amd64 -t " + tag + " --push " + common}},
		{"docker multi", NewDocker(), multi, false, []string{
			"docker buildx build --platform linux/amd64,linux/arm64 -t " + tag + " --load " + common}},
		{"docker multi push", NewDocker(), multi, true, []string{
			"docker buildx build --platform linux/amd64,linux/arm64 -t " + tag + " --push " + common}},
		{"docker native", NewDocker(), nil, false, []string{
			"docker buildx build -t " + tag + " --load " + common}},
		{"docker native push", NewDocker(), nil, true, []string{
			"docker buildx build -t " + tag + " --push " + common}},
	}
	for _, exe := range []string{BuilderPodman, BuilderBuildah} {
		clean := exe + " manifest rm " + tag + " || true"
		push := exe + " manifest push --all " + tag + " docker://" + tag
		tests = append(tests,
			stepsCase{exe + " single", NewBuildah(exe), single, false, []string{clean,
				exe + " build --platform linux/amd64 --manifest " + tag + " " + common}},
			stepsCase{exe + " single push", NewBuildah(exe), single, true, []string{clean,
				exe + " build --platform linux/amd64 --manifest " + tag + " " + common, push}},
			stepsCase{exe + " multi", NewBuildah(exe), multi, false, []string{clean,
				exe + " build --platform linux/amd64,linux/arm64 --manifest " + tag + " --jobs 2 " + common}},
			stepsCase{exe + " multi push", NewBuildah(exe), multi, true, []string{clean,
				exe + " build --platform linux/amd64,linux/arm64 --manifest " + tag + " --jobs 2 " + common, push}},
			stepsCase{exe + " native", NewBuildah(exe), nil, false, []string{clean,
				exe + " build --manifest " + tag + " " + common}},
			stepsCase{exe + " native push", NewBuildah(exe), nil, true, []string{clean,
				exe + " build --manifest " + tag + " " + common, push}},
		)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := lines(tt.builder.BuildSteps(BuildOptions{
				ImageTag:       tag,
				DockerfilePath: "build/Dockerfile.app",
				BuildContext:   ".",
				Platforms:      tt.platforms,
				Push:           tt.push,
				// Maps: passed sorted by key, so the same plan gives the same command.
				BuildArgs: map[string]string{"Z": "1", "BASE": "reg/owner/base:1.0.0"},
				Labels:    map[string]string{"b": "2", "a": "1"},
			}))
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("steps:\n got  %q\n want %q", got, tt.want)
			}
		})
	}
}

// With SBOM, docker's build adds --sbom=true, loaded or pushed.
func TestDockerSBOM(t *testing.T) {
	for _, push := range []bool{false, true} {
		output := "--load"
		if push {
			output = "--push"
		}
		got := lines(NewDocker().BuildSteps(BuildOptions{
			ImageTag: "reg/owner/app:1.0.0", DockerfilePath: "Dockerfile", BuildContext: ".",
			Platforms: []string{"linux/amd64", "linux/arm64"}, Push: push, SBOM: true,
		}))
		want := "docker buildx build --platform linux/amd64,linux/arm64 -t reg/owner/app:1.0.0 " + output + " --sbom=true -f Dockerfile ."
		if len(got) != 1 || got[0] != want {
			t.Errorf("push=%v: steps = %q, want [%q]", push, got, want)
		}
	}
}

// The containerd image store is told apart from the classic one by the
// driver-type `docker info` reports in DriverStatus.
func TestUsesContainerdStore(t *testing.T) {
	tests := []struct {
		name, status string
		want         bool
		wantErr      bool
	}{
		{"containerd", `[["driver-type","io.containerd.snapshotter.v1"]]`, true, false},
		{"classic overlay2", `[["Backing Filesystem","extfs"],["Supports d_type","true"],["Using metacopy","false"],["Native Overlay Diff","true"],["userxattr","false"]]`, false, false},
		{"empty", `null`, false, false},
		{"not json", `overlay2`, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := usesContainerdStore([]byte(tt.status + "\n"))
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("usesContainerdStore(%s) = %v, %v; want %v, error %v", tt.status, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// runLogin runs a login step against a fake `docker` that records its
// arguments and stdin, and returns what it printed and what docker received.
func runLogin(t *testing.T, step Step, env ...string) (output, dockerArgs, dockerStdin string) {
	t.Helper()
	dir := t.TempDir()
	fake := "#!/bin/sh\necho \"$@\" > " + filepath.Join(dir, "args") + "\ncat > " + filepath.Join(dir, "stdin") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(step.Args[0], step.Args[1:]...)
	cmd.Env = append([]string{"PATH=" + dir + ":" + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("login step failed: %v\n%s", err, out)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	return string(out), strings.TrimSpace(string(args)), string(stdin)
}

// The login takes the credentials from the environment, the password through
// stdin (never argv, byte for byte); without REGISTRY_USERNAME it keeps the
// credentials already configured instead of failing.
func TestLoginCommand(t *testing.T) {
	step := NewDocker().LoginCommand("registry.example.com")
	if strings.Contains(line(step), "-p ") {
		t.Errorf("login must not pass the password on argv: %q", line(step))
	}

	_, args, stdin := runLogin(t, step, "REGISTRY_USERNAME=bot", `REGISTRY_PASSWORD=s3cr\et -n`)
	if args != "login -u bot --password-stdin registry.example.com" {
		t.Errorf("docker args = %q", args)
	}
	if stdin != `s3cr\et -n` {
		t.Errorf("password on stdin = %q, want it unchanged and without a newline", stdin)
	}

	_, args, _ = runLogin(t, NewDocker().LoginCommand(""), "REGISTRY_USERNAME=bot", "REGISTRY_PASSWORD=x")
	if args != "login -u bot --password-stdin" {
		t.Errorf("docker args without a registry URL = %q, want Docker Hub (no URL)", args)
	}

	out, args, _ := runLogin(t, step)
	if args != "" || !strings.Contains(out, "REGISTRY_USERNAME is not set: using the registry credentials already configured") {
		t.Errorf("without credentials: docker ran with %q, output %q", args, out)
	}
}

// The registry URL is quoted in the login script; the buildah cleanup is a
// plain command (no shell).
func TestShellSteps_QuoteTheirArguments(t *testing.T) {
	if got := line(loginCommand("docker", "reg;rm -rf x")); !strings.HasSuffix(got, `--password-stdin 'reg;rm -rf x'`) {
		t.Errorf("login = %q, want the URL quoted", got)
	}
	clean := NewBuildah(BuilderPodman).BuildSteps(BuildOptions{ImageTag: "acme/app:1.0.0", Platforms: []string{"linux/amd64"}})[0]
	if strings.Join(clean.Args, " ") != "podman manifest rm acme/app:1.0.0" || !clean.IgnoreError {
		t.Errorf("cleanup = %+v", clean)
	}
}

// run runs a step and returns its combined output.
func run(t *testing.T, step Step) (string, error) {
	t.Helper()
	out, err := exec.Command(step.Args[0], step.Args[1:]...).CombinedOutput()
	return string(out), err
}

// A dry run prints each real command, quoted, instead of running it: quotes
// and shell syntax in an argument are printed, never run.
func TestMock_PrintsTheRealCommand(t *testing.T) {
	m, err := GetBuilder(BuilderPodman, ModeMock)
	if err != nil {
		t.Fatal(err)
	}
	opts := BuildOptions{
		ImageTag: "acme/app:1.0.0", DockerfilePath: "Dockerfile", BuildContext: ".",
		Platforms: []string{"linux/amd64"}, Push: true,
		Labels: map[string]string{"note": "it's $(touch pwned) `id`"},
	}
	real := NewBuildah(BuilderPodman).BuildSteps(opts)
	steps := m.BuildSteps(opts)
	if len(steps) != len(real) {
		t.Fatalf("%d dry-run steps, want one per real step (%d)", len(steps), len(real))
	}
	for i, step := range steps {
		if step.IgnoreError != real[i].IgnoreError {
			t.Errorf("step %d: IgnoreError = %v, want the real step's", i, step.IgnoreError)
		}
		out, err := run(t, step)
		if err != nil {
			t.Fatalf("dry-run step %d failed: %v\n%s", i, err, out)
		}
		want := MockDryRunPrefix + " Would execute: {" + ShellJoin(real[i].Args) + "}\n" + MockSuccessMarker + "\n"
		if out != want {
			t.Errorf("step %d output:\n%s\nwant:\n%s", i, out, want)
		}
	}
	if _, err := os.Stat("pwned"); err == nil {
		t.Error("an argument was run by the shell")
	}
}

// With failures (--with-errors), the last build step of about half the images
// fails, always the same ones; earlier steps and the login never fail.
func TestMock_FailuresAreReproducible(t *testing.T) {
	m, err := GetBuilder(BuilderPodman, ModeMockError)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	tags := []string{"o/a:1", "o/b:1", "o/c:1", "o/d:1", "o/e:1", "o/f:1", "o/g:1", "o/h:1"}
	for _, tag := range tags {
		steps := m.BuildSteps(BuildOptions{ImageTag: tag, Platforms: []string{"linux/amd64"}})
		again := m.BuildSteps(BuildOptions{ImageTag: tag, Platforms: []string{"linux/amd64"}})
		if strings.Join(lines(steps), "\n") != strings.Join(lines(again), "\n") {
			t.Errorf("%s: the steps differ between two runs", tag)
		}
		for i, step := range steps {
			out, err := run(t, step)
			if i < len(steps)-1 && err != nil {
				t.Errorf("%s: step %d failed; only the last may", tag, i)
			}
			if i == len(steps)-1 && err != nil {
				failed++
				if !strings.Contains(out, MockErrorMarker+" simulated build failure") {
					t.Errorf("%s: failure output = %q", tag, out)
				}
			}
		}
	}
	if failed == 0 || failed == len(tags) {
		t.Errorf("%d of %d images failed, want some but not all", failed, len(tags))
	}
	if out, err := run(t, m.LoginCommand("registry.example.com")); err != nil {
		t.Errorf("dry-run login failed: %v\n%s", err, out)
	}
}

func TestGetBuilder(t *testing.T) {
	for _, name := range []string{"docker", "podman", "buildah", " Docker "} {
		if _, err := GetBuilder(name, ModeNormal); err != nil {
			t.Errorf("GetBuilder(%q) = %v", name, err)
		}
	}
	for _, name := range []string{"kaniko", "mock", ""} {
		if _, err := GetBuilder(name, ModeNormal); err == nil || !strings.Contains(err.Error(), "supported: docker, podman, buildah") {
			t.Errorf("GetBuilder(%q) error = %v, want unsupported", name, err)
		}
	}
	if _, err := GetBuilder("docker", "fast"); err == nil {
		t.Error(`GetBuilder("docker", "fast") succeeded, want an unknown mode error`)
	}
	for mode, fail := range map[BuilderMode]bool{ModeMock: false, ModeMockError: true} {
		b, err := GetBuilder("podman", mode)
		if err != nil {
			t.Fatal(err)
		}
		if m, ok := b.(*MockBuilder); !ok || m.Fail != fail || b.Validate() != nil {
			t.Errorf("mode %s: builder = %#v", mode, b)
		}
	}
}

// The availability checks of a parent: without push the local store first,
// then the registry; with push the registry only (a local-only parent would
// never reach it). A dry run prints them and reports the parent missing.
func TestAvailableSteps(t *testing.T) {
	for b, want := range map[Builder][]string{
		NewDocker():                {"docker image inspect r/o/app:1", "docker buildx imagetools inspect r/o/app:1"},
		NewBuildah(BuilderPodman):  {"podman manifest exists r/o/app:1", "podman manifest inspect docker://r/o/app:1"},
		NewBuildah(BuilderBuildah): {"buildah manifest inspect r/o/app:1", "buildah manifest inspect docker://r/o/app:1"},
	} {
		if got := lines(b.AvailableSteps("r/o/app:1", false)); !slices.Equal(got, want) {
			t.Errorf("AvailableSteps(push=false) = %q, want %q", got, want)
		}
		if got := lines(b.AvailableSteps("r/o/app:1", true)); !slices.Equal(got, want[1:]) {
			t.Errorf("AvailableSteps(push=true) = %q, want %q", got, want[1:])
		}
	}
	m, _ := GetBuilder(BuilderDocker, ModeMock)
	for _, step := range m.AvailableSteps("r/o/app:1", false) {
		out, err := run(t, step)
		if err == nil || !strings.HasPrefix(out, MockDryRunPrefix+" Would check: {docker ") {
			t.Errorf("dry-run check: err=%v output=%q", err, out)
		}
	}
}
