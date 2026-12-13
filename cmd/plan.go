package cmd

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/internal/plan"
)

func newPlanCmd(g *globalOptions) *cobra.Command {
	var (
		o          planOptions
		gitStatus  bool
		outputPath string
		format     string
	)
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Create build execution plan",
		Long: `Create the build plan: every image (or, with --changed-only, the changed ones
and their children) with the commands that build it, parents before children.
Dockerfiles are built in place from the dockerfiles directory, each with its own
folder as the build context; each image gets --build-arg BASE=<parent image>.
Fails if versions need a bump (see validate).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			cfg, err := loadConfig(cmd, g, &o.sourceOptions, o.overrides(cmd.Flags()))
			if err != nil {
				return err
			}
			cfg.Config.Mode = o.mode()

			if gitStatus {
				status := config.NewChangeDetector(cfg, ".").GetGitStatus()
				printLine(out, "Git Repository Status:")
				for _, key := range slices.Sorted(maps.Keys(status)) {
					printf(out, "  %s: %v\n", key, status[key])
				}
				printLine(out)
			}

			buildPlan, done, err := plan.Resolve(cfg)
			if err != nil {
				return err
			}
			if done {
				printLine(out, "No changed images detected - nothing to build")
				return nil
			}

			if outputPath == "" {
				if err := plan.NewFormatter(buildPlan, out).Format(format); err != nil {
					return fmt.Errorf("failed to format plan: %w", err)
				}
				return nil
			}
			// Save to file: JSON or YAML, from the extension unless --format
			// says otherwise (the default "human" format is display only).
			if !cmd.Flags().Changed("format") {
				format = "yaml"
				if strings.EqualFold(filepath.Ext(outputPath), ".json") {
					format = "json"
				}
			}
			if err := buildPlan.SaveToFile(outputPath, format); err != nil {
				return fmt.Errorf("failed to save plan: %w", err)
			}
			printf(out, "✓ Plan saved to %s\n", outputPath)
			printf(out, "  Total commands: %d\n", buildPlan.GetTotalCommands())
			printf(out, "  Levels: %d\n", buildPlan.GetTotalBatches())
			printf(out, "  Max parallelism: %d workers\n", buildPlan.Metadata.Workers)
			return nil
		},
	}
	o.register(cmd.Flags())
	cmd.Flags().BoolVar(&gitStatus, "git-status", false, "show git repository status")
	cmd.Flags().StringVar(&outputPath, "output", "", "save plan to file (JSON for .json, else YAML, unless --format is set)")
	cmd.Flags().StringVar(&format, "format", "human", "output format: human, json, yaml, commands, graph")
	return cmd
}
