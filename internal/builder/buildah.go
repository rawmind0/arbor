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
//  1. Remove a previous local list of the same tag, if any (IgnoreError: there
//     may be none). --manifest adds to an existing list and only skips an
//     image already in it, so rebuilding a tag after a change (or at another
//     commit: the revision label) would leave the old image in the list next
//     to the new one.
//  2. Build with --manifest. Platforms share one --jobs pool (default 1, i.e.
//     one platform at a time), so a multi-arch build gets one job per platform.
//  3. With opts.Push, `manifest push --all` to the same tag.
func (b *Buildah) BuildSteps(opts BuildOptions) []Step {
	clean := Step{Args: []string{b.executable, "manifest", "rm", opts.ImageTag}, IgnoreError: true}

	build := NewCommandBuilder(b.executable, "build")
	build.AddParamValue("--platform", strings.Join(opts.Platforms, ","))
	build.AddParamValue("--manifest", opts.ImageTag)
	if len(opts.Platforms) > 1 {
		build.AddParamValue("--jobs", strconv.Itoa(len(opts.Platforms)))
	}
	steps := []Step{clean, {Args: addCommon(build, opts)}}

	if opts.Push {
		steps = append(steps, Step{Args: []string{b.executable, "manifest", "push", "--all", opts.ImageTag, "docker://" + opts.ImageTag}})
	}
	return steps
}

// AvailableSteps checks tag in the registry (the docker:// transport) and,
// without push, first as a local manifest list, what BuildSteps builds (see
// Builder.AvailableSteps).
func (b *Buildah) AvailableSteps(tag string, push bool) []Step {
	registry := Step{Args: []string{b.executable, "manifest", "inspect", "docker://" + tag}}
	if push {
		return []Step{registry}
	}
	local := Step{Args: []string{b.executable, "manifest", "inspect", tag}}
	if b.executable == BuilderPodman {
		local = Step{Args: []string{BuilderPodman, "manifest", "exists", tag}}
	}
	return []Step{local, registry}
}

// LoginCommand logs the executable in to url (see loginCommand).
func (b *Buildah) LoginCommand(url string) Step {
	return loginCommand(b.executable, url)
}

// Validate checks that the executable is available.
func (b *Buildah) Validate() error {
	if exec.Command(b.executable, "--version").Run() != nil {
		return fmt.Errorf("%s is not available in PATH", b.executable)
	}
	return nil
}
