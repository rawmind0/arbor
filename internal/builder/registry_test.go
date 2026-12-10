package builder

import (
	"strings"
	"testing"
)

func joinAll(s [][]string) []string {
	out := make([]string, len(s))
	for i, step := range s {
		out[i] = strings.Join(step, " ")
	}
	return out
}

// buildStep returns the build command of an image's steps (podman/buildah
// first drop the old local manifest list).
func buildStep(steps [][]string) []string {
	for _, step := range steps {
		if !strings.Contains(strings.Join(step, " "), "manifest rm") {
			return step
		}
	}
	return nil
}

type stepsCase struct {
	name      string
	builder   Builder
	platforms []string
	push      bool
	want      []string
}

// Every builder builds single- and multi-arch images the same way: one build for
// all platforms, kept local without push and pushed with it.
//   - docker: a single `buildx build` with --load or --push.
//   - podman/buildah: drop the old local list, build into it with --manifest (one
//     --jobs per platform when multi-arch), then `manifest push --all` with push.
func TestBuildSteps(t *testing.T) {
	const tag = "reg/owner/app:1.0.0"
	const common = "-f build/Dockerfile.app ."
	single, multi := []string{"linux/amd64"}, []string{"linux/amd64", "linux/arm64"}
	clean := func(exe string) string {
		return "sh -c " + exe + " manifest rm " + tag + " >/dev/null 2>&1 || true"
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
	}
	for _, exe := range []string{BuilderPodman, BuilderBuildah} {
		push := exe + " manifest push --all " + tag + " docker://" + tag
		tests = append(tests,
			stepsCase{exe + " single", NewBuildah(exe), single, false, []string{clean(exe),
				exe + " build --platform linux/amd64 --manifest " + tag + " " + common}},
			stepsCase{exe + " single push", NewBuildah(exe), single, true, []string{clean(exe),
				exe + " build --platform linux/amd64 --manifest " + tag + " " + common, push}},
			stepsCase{exe + " multi", NewBuildah(exe), multi, false, []string{clean(exe),
				exe + " build --platform linux/amd64,linux/arm64 --manifest " + tag + " --jobs 2 " + common}},
			stepsCase{exe + " multi push", NewBuildah(exe), multi, true, []string{clean(exe),
				exe + " build --platform linux/amd64,linux/arm64 --manifest " + tag + " --jobs 2 " + common, push}},
		)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := joinAll(tt.builder.BuildSteps(BuildOptions{
				ImageTag:       tag,
				DockerfilePath: "build/Dockerfile.app",
				BuildContext:   ".",
				Platforms:      tt.platforms,
				Push:           tt.push,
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
		got := joinAll(NewDocker().BuildSteps(BuildOptions{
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

func TestLoginCommand(t *testing.T) {
	login := strings.Join(NewDocker().LoginCommand("docker.io"), " ")
	if !strings.Contains(login, `printf "%s" "$REGISTRY_PASSWORD" | docker login`) || !strings.Contains(login, "--password-stdin") {
		t.Errorf("login should pipe the env password with printf to --password-stdin: %q", login)
	}
	if strings.Contains(login, "-p ") {
		t.Errorf("login must not pass the password on argv: %q", login)
	}
}

func TestMockWrapsBuildSteps(t *testing.T) {
	m, err := GetBuilder(BuilderDocker, ModeMock)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range m.BuildSteps(BuildOptions{ImageTag: "reg/owner/app:1.0.0", Platforms: []string{"linux/amd64"}, Push: true}) {
		if !IsMockCommand(strings.Join(step, " ")) {
			t.Errorf("build step not wrapped for dry-run: %v", step)
		}
	}
}
