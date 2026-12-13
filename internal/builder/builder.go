package builder

import (
	"fmt"
	"strings"
)

// BuilderMode represents the execution mode for builders
type BuilderMode string

const (
	ModeNormal    BuilderMode = "normal"     // Use real builder (default)
	ModeMock      BuilderMode = "mock"       // Dry run: print each command instead of running it
	ModeMockError BuilderMode = "mock-error" // Dry run with simulated failures (about half the images)
)

// Builder name constants
const (
	BuilderDocker  = "docker"
	BuilderPodman  = "podman"
	BuilderBuildah = "buildah"
)

// SupportedBuilders lists the builders config.builder may name.
var SupportedBuilders = []string{BuilderDocker, BuilderPodman, BuilderBuildah}

// GetBuilder returns the builder name (case-insensitive) in mode: the real one,
// or wrapped for a dry run.
func GetBuilder(name string, mode BuilderMode) (Builder, error) {
	var real Builder
	switch strings.ToLower(strings.TrimSpace(name)) {
	case BuilderDocker:
		real = NewDocker()
	case BuilderPodman:
		real = NewBuildah(BuilderPodman)
	case BuilderBuildah:
		real = NewBuildah(BuilderBuildah)
	default:
		return nil, fmt.Errorf("unsupported builder %q (supported: %s)", name, strings.Join(SupportedBuilders, ", "))
	}

	switch mode {
	case "", ModeNormal:
		return real, nil
	case ModeMock:
		return &MockBuilder{RealBuilder: real}, nil
	case ModeMockError:
		return &MockBuilder{RealBuilder: real, Fail: true}, nil
	default:
		return nil, fmt.Errorf("unknown builder mode %q", mode)
	}
}

// IsBuilderSupported checks if a builder is supported
func IsBuilderSupported(name string) bool {
	_, err := GetBuilder(name, ModeNormal)
	return err == nil
}
