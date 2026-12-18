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
func (d *Docker) BuildSteps(opts BuildOptions) []Step {
	build := NewCommandBuilder(BuilderDocker, "buildx").AddParam("build")
	build.AddParamValue("--platform", strings.Join(opts.Platforms, ","))
	build.AddParamValue("-t", opts.ImageTag)
	if opts.Push {
		build.AddParam("--push")
	} else {
		build.AddParam("--load")
	}
	build.AddFlag("--sbom=true", opts.SBOM)
	return []Step{{Args: addCommon(build, opts)}}
}

// AvailableSteps checks tag in the registry and, without push, first in the
// local image store (see Builder.AvailableSteps).
func (d *Docker) AvailableSteps(tag string, push bool) []Step {
	registry := Step{Args: []string{BuilderDocker, "buildx", "imagetools", "inspect", tag}}
	if push {
		return []Step{registry}
	}
	return []Step{{Args: []string{BuilderDocker, "image", "inspect", tag}}, registry}
}

// LoginCommand logs docker in to url (see loginCommand).
func (d *Docker) LoginCommand(url string) Step {
	return loginCommand(BuilderDocker, url)
}

// Validate checks that docker, its daemon and the buildx plugin are usable.
func (d *Docker) Validate() error {
	if exec.Command(BuilderDocker, "--version").Run() != nil {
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
// build args, labels, and the build context (added last, as a positional
// argument). The caller adds platform/tag/output flags.
func addCommon(build *CommandBuilder, opts BuildOptions) []string {
	build.AddParamValue("-f", opts.DockerfilePath)
	build.AddMap("--build-arg", opts.BuildArgs)
	build.AddMap("--label", opts.Labels)
	build.AddParam(opts.BuildContext)
	return build.Build()
}

// loginCommand logs executable in to url (Docker Hub when empty) with
// REGISTRY_USERNAME / REGISTRY_PASSWORD. The password goes through stdin,
// written with printf "%s" so it reaches login byte for byte (echo may
// interpret backslashes or a leading "-n" and adds a newline). Without
// REGISTRY_USERNAME it logs in nothing: the credentials already configured
// (a docker login done before, a credential helper, a CI login step) are used.
func loginCommand(executable, url string) Step {
	if url != "" {
		url = " " + ShellQuote(url)
	}
	script := `if [ -z "${REGISTRY_USERNAME:-}" ]; then ` +
		`echo "REGISTRY_USERNAME is not set: using the registry credentials already configured"; exit 0; fi; ` +
		fmt.Sprintf(`printf "%%s" "$REGISTRY_PASSWORD" | %s login -u "$REGISTRY_USERNAME" --password-stdin%s`, executable, url)
	return Step{Args: []string{"sh", "-c", script}}
}
