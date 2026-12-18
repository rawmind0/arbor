package builder

import (
	"fmt"
	"maps"
	"slices"
)

// Builder turns one image's build options into the commands that build it.
type Builder interface {
	// BuildSteps returns the steps that build every platform of one image
	// (one or many) under opts.ImageTag. Without opts.Push the result stays
	// in the local image store, so a child's `FROM name:version` resolves
	// locally; with opts.Push it is pushed to the registry. Each builder
	// encodes its own mechanism (docker buildx --load/--push; buildah/podman
	// --manifest + manifest push).
	BuildSteps(opts BuildOptions) []Step

	// LoginCommand logs in to the registry url with the REGISTRY_USERNAME /
	// REGISTRY_PASSWORD environment variables, or keeps the credentials
	// already configured when REGISTRY_USERNAME is not set.
	LoginCommand(url string) Step

	// AvailableSteps return the checks that tag can be used as a parent: it
	// is available when one of them succeeds. Without push, the local image
	// store first, then the registry (a child's build pulls it). With push,
	// the registry only: an image that is only local (an earlier local build,
	// or a push that failed after its build) would never be pushed, and the
	// pushed children would name a parent the registry doesn't have.
	AvailableSteps(tag string, push bool) []Step

	// Validate checks that the builder can run here.
	Validate() error
}

// Step is one command of a build: its arguments (executable first).
type Step struct {
	Args []string `json:"args" yaml:"args"`
	// IgnoreError marks a step whose failure is expected and harmless (e.g.
	// removing a local manifest list that may not exist): it does not fail
	// the build, and its output is dropped when it fails.
	IgnoreError bool `json:"ignore_error,omitempty" yaml:"ignore_error,omitempty"`
}

// BuildOptions contains all options for a multi-platform image build.
type BuildOptions struct {
	ImageTag       string // the (manifest) tag, e.g. registry/owner/name:version
	DockerfilePath string
	BuildContext   string
	Platforms      []string // target platforms, e.g. ["linux/amd64", "linux/arm64"]
	Push           bool     // push the result to the registry (else keep it local)
	SBOM           bool     // attach an SBOM attestation (docker only)
	BuildArgs      map[string]string
	Labels         map[string]string
}

// CommandBuilder helps construct commands with flexibility
type CommandBuilder struct {
	args []string
}

// NewCommandBuilder creates a new command builder
func NewCommandBuilder(executable, command string) *CommandBuilder {
	return &CommandBuilder{
		args: []string{executable, command},
	}
}

// AddParam adds a single parameter
func (c *CommandBuilder) AddParam(param string) *CommandBuilder {
	c.args = append(c.args, param)
	return c
}

// AddParamValue adds a parameter with its value, unless the value is empty.
func (c *CommandBuilder) AddParamValue(param, value string) *CommandBuilder {
	if value != "" {
		c.args = append(c.args, param, value)
	}
	return c
}

// AddFlag adds a flag if enabled
func (c *CommandBuilder) AddFlag(flag string, enabled bool) *CommandBuilder {
	if enabled {
		c.args = append(c.args, flag)
	}
	return c
}

// AddMap adds multiple key-value pairs with the same parameter, sorted by key
// so the same plan always yields the same command.
func (c *CommandBuilder) AddMap(param string, values map[string]string) *CommandBuilder {
	for _, k := range slices.Sorted(maps.Keys(values)) {
		c.args = append(c.args, param, fmt.Sprintf("%s=%s", k, values[k]))
	}
	return c
}

// Build returns the constructed command
func (c *CommandBuilder) Build() []string {
	return c.args
}
