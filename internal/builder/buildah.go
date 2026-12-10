package builder

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Buildah implements Builder for buildah and podman (`podman build` runs
// buildah, so both take the same flags). Every image, single- or multi-arch, is
// built into a local manifest list named after its tag.
type Buildah struct {
	executable string // buildah or podman
}

// NewBuildah creates a builder that runs executable (buildah or podman).
func NewBuildah(executable string) *Buildah {
	return &Buildah{executable: executable}
}

// BuildSteps builds every platform of the image into the local manifest list
// opts.ImageTag, so a child's `FROM name:version` resolves the matching
// platform locally, and with opts.Push pushes the list and its images.
//
// The steps are:
//  1. Remove a previous local list of the same tag, if any. --manifest adds to
//     an existing list and only skips an image already in it, so rebuilding a
//     tag after a change (or at another commit: the revision label) would leave
//     the old image in the list next to the new one.
//  2. Build with --manifest. Platforms share one --jobs pool (default 1, i.e.
//     one platform at a time), so a multi-arch build gets one job per platform.
//  3. With opts.Push, `manifest push --all` to the same tag.
func (b *Buildah) BuildSteps(opts BuildOptions) [][]string {
	clean := []string{"sh", "-c",
		fmt.Sprintf("%s manifest rm %s >/dev/null 2>&1 || true", b.executable, opts.ImageTag)}

	build := NewCommandBuilder(b.executable, "build")
	build.AddParamValue("--platform", strings.Join(opts.Platforms, ","))
	build.AddParamValue("--manifest", opts.ImageTag)
	if len(opts.Platforms) > 1 {
		build.AddParamValue("--jobs", strconv.Itoa(len(opts.Platforms)))
	}
	steps := [][]string{clean, addCommon(build, opts)}

	if opts.Push {
		steps = append(steps, NewCommandBuilder(b.executable, "manifest").
			AddParam("push").AddParam("--all").AddParam(opts.ImageTag).AddParam("docker://"+opts.ImageTag).Build())
	}
	return steps
}

// LoginCommand authenticates to the registry using REGISTRY_USERNAME /
// REGISTRY_PASSWORD (password via stdin).
func (b *Buildah) LoginCommand(url string) []string {
	return loginCommand(b.executable, url)
}

// IsAvailable checks if the executable is available
func (b *Buildah) IsAvailable() bool {
	return exec.Command(b.executable, "--version").Run() == nil
}

// Validate checks if the builder is properly configured
func (b *Buildah) Validate() error {
	if !b.IsAvailable() {
		return fmt.Errorf("%s is not available in PATH", b.executable)
	}
	return nil
}

// Name returns the builder name
func (b *Buildah) Name() string {
	return b.executable
}

// Version returns the builder version
func (b *Buildah) Version() (string, error) {
	return execVersion(b.executable)
}
