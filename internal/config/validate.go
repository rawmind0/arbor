package config

import (
	"fmt"

	"github.com/rs/zerolog/log"

	"github.com/rawmind0/arbor/internal/builder"
)

// ValidateBuild runs the buildability checks shared by validate, plan and build:
// every Dockerfile follows the BASE contract (see ValidateDockerfiles), and
// the copies change detection can't follow are reported (see
// ChangeDetectionWarnings). Unlike Validate it reads the Dockerfiles from disk. Builder availability is a separate, build-only
// concern (see ValidateBuilder).
func (c *Config) ValidateBuild() error {
	if err := c.ValidateDockerfiles(); err != nil {
		return fmt.Errorf("invalid Dockerfiles:\n%w", err)
	}
	for _, w := range c.ChangeDetectionWarnings() {
		log.Warn().Msg(w)
	}
	return nil
}

// ValidateBuilder checks that the configured builder is supported and available.
// It honors the builder mode, so mock/dry-run modes use the no-op mock builder
// and never probe a real docker/podman daemon. Call this from commands that
// actually run the builder (e.g. build), after the mode has been set.
func (c *Config) ValidateBuilder() error {
	builderInstance, err := builder.GetBuilder(c.Config.Builder, builder.BuilderMode(c.Config.Mode))
	if err != nil {
		return fmt.Errorf("unsupported builder '%s': %w", c.Config.Builder, err)
	}
	return builderInstance.Validate()
}

// allImages returns every image across all sources, flattened across the
// hierarchy, in a stable order (sources as SourceIDs, parents before children).
func (c *Config) allImages() []*ImageConfig {
	var out []*ImageConfig
	for _, id := range c.SourceIDs() {
		walkImages(c.Sources[id].Images, func(img *ImageConfig) { out = append(out, img) })
	}
	return out
}
