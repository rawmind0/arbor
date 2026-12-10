package builder

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// Docker implements Builder with `docker buildx build`, for one or many
// platforms alike.
type Docker struct{}

// NewDocker creates a new docker (buildx) builder.
func NewDocker() *Docker {
	return &Docker{}
}

// BuildSteps is a single `docker buildx build` for every platform of the image.
// With opts.Push the result goes straight to the registry (--push); otherwise
// it is loaded into the local image store (--load) so a child's
// `FROM name:version` resolves locally. opts.SBOM adds an SBOM attestation per
// platform (--sbom=true). A --load of several platforms or of an SBOM needs the
// containerd image store (see ContainerdImageStore).
func (d *Docker) BuildSteps(opts BuildOptions) [][]string {
	build := NewCommandBuilder(BuilderDocker, "buildx").AddParam("build")
	build.AddParamValue("--platform", strings.Join(opts.Platforms, ","))
	build.AddParamValue("-t", opts.ImageTag)
	if opts.Push {
		build.AddParam("--push")
	} else {
		build.AddParam("--load")
	}
	build.AddFlag("--sbom=true", opts.SBOM)
	return [][]string{addCommon(build, opts)}
}

// LoginCommand authenticates to the registry using credentials from the
// REGISTRY_USERNAME / REGISTRY_PASSWORD environment variables (password via
// stdin so it never appears on argv).
func (d *Docker) LoginCommand(url string) []string {
	return loginCommand(BuilderDocker, url)
}

// IsAvailable checks if docker is available
func (d *Docker) IsAvailable() bool {
	return exec.Command(BuilderDocker, "--version").Run() == nil
}

// Validate checks that docker, its daemon and the buildx plugin are usable.
func (d *Docker) Validate() error {
	if !d.IsAvailable() {
		return fmt.Errorf("docker is not available in PATH")
	}
	if err := exec.Command(BuilderDocker, "info").Run(); err != nil {
		return fmt.Errorf("docker daemon is not accessible")
	}
	if err := exec.Command(BuilderDocker, "buildx", "version").Run(); err != nil {
		return fmt.Errorf("docker buildx is not available")
	}
	return nil
}

// Name returns the builder name
func (d *Docker) Name() string {
	return BuilderDocker
}

// Version returns the docker version
func (d *Docker) Version() (string, error) {
	return execVersion(BuilderDocker)
}

// containerdSnapshotter is the DriverStatus driver-type of the containerd image
// store.
const containerdSnapshotter = "io.containerd.snapshotter.v1"

// ContainerdImageStore reports whether the docker daemon uses the containerd
// image store, the one that can load multi-platform images and attestations
// (the default since Docker 29; older installs keep the classic store).
func ContainerdImageStore() (bool, error) {
	out, err := exec.Command(BuilderDocker, "info", "--format", "{{json .DriverStatus}}").Output()
	if err != nil {
		return false, fmt.Errorf("docker info: %w", err)
	}
	return usesContainerdStore(out)
}

// usesContainerdStore parses `docker info`'s DriverStatus (pairs of name and
// value) and looks for the containerd snapshotter driver-type.
func usesContainerdStore(driverStatus []byte) (bool, error) {
	var status [][]string
	if err := json.Unmarshal(driverStatus, &status); err != nil {
		return false, fmt.Errorf("docker info: unexpected DriverStatus %q: %w", strings.TrimSpace(string(driverStatus)), err)
	}
	for _, pair := range status {
		if len(pair) == 2 && pair[0] == "driver-type" && pair[1] == containerdSnapshotter {
			return true, nil
		}
	}
	return false, nil
}

// addCommon appends the parameters shared by every builder: the Dockerfile,
// build args, labels, extra args, and the build context (added last, as a
// positional argument). The caller adds platform/tag/output flags.
func addCommon(build *CommandBuilder, opts BuildOptions) []string {
	build.AddParamValue("-f", opts.DockerfilePath)
	build.AddMap("--build-arg", opts.BuildArgs)
	build.AddMap("--label", opts.Labels)
	build.AddExtra(opts.ExtraArgs)
	build.AddParam(opts.BuildContext)
	return build.Build()
}

// loginCommand logs executable in to url with REGISTRY_USERNAME /
// REGISTRY_PASSWORD. The password goes through stdin, written with printf "%s"
// so it reaches login byte for byte (echo may interpret backslashes or a
// leading "-n" and adds a newline).
func loginCommand(executable, url string) []string {
	return []string{
		"sh", "-c",
		fmt.Sprintf(`printf "%%s" "$REGISTRY_PASSWORD" | %s login -u "$REGISTRY_USERNAME" --password-stdin %s`,
			executable, url),
	}
}

// execVersion returns `<executable> --version`, trimmed.
func execVersion(executable string) (string, error) {
	output, err := exec.Command(executable, "--version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}
