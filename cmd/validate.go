package cmd

import (
	"fmt"

	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/rawmind0/arbor/internal/version"
)

func newValidateCmd(g *globalOptions) *cobra.Command {
	var (
		o   sourceOptions
		fix bool
	)
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate configuration, Dockerfiles and version cascading",
		Long: `Validate the configuration and every image's Dockerfile, then check versions.
Each Dockerfile must start with 'ARG BASE' and build its final stage FROM ${BASE}
so arbor can inject the parent image (--build-arg BASE=<parent tag>).
An image changed since --base-ref (default: master, then main) needs a version
bump, cascading to its children; --fix writes the required bumps.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			cfg, err := loadConfig(cmd, g, &o, map[string]any{})
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}
			if err := cfg.ValidateBuild(); err != nil {
				return err
			}
			printLine(out, "✓ Configuration is valid")

			validator := version.NewValidator(cfg)
			result, err := validator.Validate()
			if err != nil {
				return fmt.Errorf("failed to validate versions: %w", err)
			}
			for _, warning := range result.Warnings {
				log.Warn().Msg(warning)
			}
			if len(result.Errors) > 0 {
				for _, e := range result.Errors {
					log.Error().Msg(e)
				}
				return fmt.Errorf("validation failed")
			}

			if len(result.UpdatesRequired) == 0 {
				printLine(out, "✓ All versions are consistent")
				return nil
			}
			printLine(out, "\n📋 Version updates required:")
			for _, line := range result.Lines() {
				printf(out, "  • %s\n", line)
			}
			if !fix {
				return fmt.Errorf("%d version update(s) required; run `arbor validate --fix`", len(result.UpdatesRequired))
			}
			return validator.Apply(result) // logs what it wrote
		},
	}
	o.register(cmd.Flags())
	cmd.Flags().BoolVar(&fix, "fix", false, "write the required version bumps")
	return cmd
}
