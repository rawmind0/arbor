package cmd

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/internal/plan"
)

func newBuildCmd(g *globalOptions) *cobra.Command {
	var (
		o        planOptions
		planFile string
		workers  int
	)
	cmd := &cobra.Command{
		Use:   "build",
		Short: "Build container images",
		Long: `Build the images: generate the plan (the same checks as 'plan' apply) or run
one saved by 'arbor plan --output'. Each image builds as soon as its parent has
been built; a failure only stops that image's children.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Ctrl-C or SIGTERM (a cancelled CI job) stops the running builds
			// and skips the rest, instead of killing arbor without a report.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			buildPlan, done, err := buildPlanFor(cmd, g, &o, planFile)
			if err != nil || done {
				return err
			}
			if workers > 0 {
				buildPlan.Metadata.Workers = workers
			}
			// A plan without a timeout gets the default, as the executor applies it.
			if buildPlan.Metadata.TaskTimeout <= 0 {
				buildPlan.Metadata.TaskTimeout = config.DefaultTaskTimeout
			}
			// Without push, docker loads every image locally: check up front that
			// the daemon's image store can hold what this plan loads, instead of
			// failing mid-build. Dry runs build nothing.
			if !buildPlan.Metadata.DryRun {
				if err := checkImageStore(buildPlan); err != nil {
					return err
				}
			}

			log.Info().
				Bool("dry_run", buildPlan.Metadata.DryRun).
				Int("queues", len(buildPlan.Queues)).
				Int("images", buildPlan.GetTotalCommands()).
				Int("platform_builds", buildPlan.GetTotalPlatforms()).
				Int("workers", buildPlan.Metadata.Workers).
				Str("task_timeout", buildPlan.Metadata.TaskTimeout.String()).
				Msg("executing build plan")

			executor := plan.NewExecutor(buildPlan.Metadata.Workers, buildPlan.Metadata.TaskTimeout)
			executor.Output = cmd.ErrOrStderr() // live build output, "[image] ..." per line
			results, execErr := executor.Execute(ctx, buildPlan)
			return report(cmd.OutOrStdout(), buildPlan, results, execErr)
		},
	}
	o.register(cmd.Flags())
	cmd.Flags().StringVar(&planFile, "plan", "", "run a plan saved by `arbor plan --output` instead of generating one (only --workers and --task-timeout apply)")
	cmd.Flags().IntVar(&workers, "workers", 0, "number of parallel builds (0 = the config's or the plan's)")
	return cmd
}

// buildPlanFor returns the plan to build: the saved planFile, or one generated
// from the config. done is true when there is nothing to build.
func buildPlanFor(cmd *cobra.Command, g *globalOptions, o *planOptions, planFile string) (*plan.BuildPlan, bool, error) {
	if planFile == "" {
		cfg, err := loadConfig(cmd, g, &o.sourceOptions, o.overrides(cmd.Flags()))
		if err != nil {
			return nil, false, err
		}
		// Real builds check docker/podman is available; dry runs need nothing.
		if err := cfg.ValidateBuilder(); err != nil {
			log.Warn().Err(err).Msg("builder validation failed; you may encounter issues during the build process")
		}
		buildPlan, done, err := plan.Resolve(cfg)
		if done {
			printLine(cmd.OutOrStdout(), "No changed images detected - nothing to build")
		}
		return buildPlan, done, err
	}

	// A saved plan runs as it was generated: refuse the flags that would only
	// have changed how it was generated.
	var unused []string
	for _, name := range append([]string{"config"}, planOnlyFlags...) {
		if cmd.Flags().Changed(name) {
			unused = append(unused, "--"+name)
		}
	}
	if len(unused) > 0 {
		return nil, false, fmt.Errorf("--plan runs a saved plan as generated: %s only apply when generating one (arbor plan)",
			strings.Join(unused, ", "))
	}
	buildPlan, err := plan.LoadFromFile(planFile)
	if err != nil {
		return nil, false, fmt.Errorf("failed to load plan: %w", err)
	}
	if o.taskTimeout != "" {
		d, err := time.ParseDuration(o.taskTimeout)
		if err != nil || d <= 0 {
			return nil, false, fmt.Errorf("invalid --task-timeout %q: want a positive duration such as 45m or 1h", o.taskTimeout)
		}
		buildPlan.Metadata.TaskTimeout = d
	}
	log.Info().Str("plan", planFile).Int("commands", buildPlan.GetTotalCommands()).Msg("loaded plan from file")
	return buildPlan, false, nil
}

// checkImageStore fails when the plan loads into Docker's local image store
// something only the containerd image store can hold (several platforms of an
// image, or SBOM attestations) and the daemon uses the classic store.
func checkImageStore(p *plan.BuildPlan) error {
	need := p.LocalLoadNeed()
	if need == "" {
		return nil
	}
	ok, err := builder.ContainerdImageStore()
	if err != nil {
		return fmt.Errorf("%s needs Docker's containerd image store, and checking it failed: %w", need, err)
	}
	if !ok {
		return fmt.Errorf("%s needs Docker's containerd image store (the default since Docker 29), "+
			"but the daemon uses the classic store: enable the containerd image store or push the images", need)
	}
	return nil
}

// failureTailLines is how many of a failed build's last output lines the
// summary repeats (the full output was streamed while it ran).
const failureTailLines = 20

// report prints the outcome of every planned image (built, already available,
// failed, or not built and why) and returns the build's error.
func report(out io.Writer, buildPlan *plan.BuildPlan, results []plan.ExecutionResult, execErr error) error {
	var succeeded, available, failed, skipped []plan.ExecutionResult
	for _, result := range results {
		switch {
		case result.Available:
			available = append(available, result)
		case result.Skipped:
			skipped = append(skipped, result)
		case result.Error != nil:
			failed = append(failed, result)
		default:
			succeeded = append(succeeded, result)
		}
	}

	if len(succeeded) > 0 {
		printf(out, "\n✓ Built %d/%d images\n", len(succeeded), buildPlan.GetTotalCommands())
		for _, result := range succeeded {
			duration := result.EndTime.Sub(result.StartTime)
			printf(out, "  ✓ %s [%s] (%.1fs)\n", result.Command.ImageTag, result.Command.Architecture, duration.Seconds())
		}
	}
	if len(available) > 0 {
		printf(out, "\n↷ Already available, not built: %d images (needed by the changed ones)\n", len(available))
		for _, result := range available {
			printf(out, "  ↷ %s\n", result.Command.ImageTag)
		}
	}
	if len(failed) > 0 {
		printf(out, "\n❌ Failed %d images\n", len(failed))
		for _, result := range failed {
			printf(out, "  ✗ %s: %v\n", result.Command.ImageTag, result.Error)
			if tail := lastLines(result.Output, failureTailLines); tail != "" {
				printf(out, "    Last output (full output above, prefixed [%s]):\n%s\n", result.Command.ImageName, tail)
			}
		}
	}
	if len(skipped) > 0 {
		printf(out, "\n⊘ Not built %d images\n", len(skipped))
		for _, result := range skipped {
			printf(out, "  ⊘ %s: %v\n", result.Command.ImageTag, result.Error)
		}
	}

	if execErr != nil {
		printf(out, "\n❌ Build failed: %v\n", execErr)
		return execErr
	}
	if len(available) > 0 {
		printf(out, "\n✓ All %d images built successfully, %d already available\n", len(succeeded), len(available))
		return nil
	}
	printf(out, "\n✓ All %d images built successfully (%d platform builds)\n", len(succeeded), buildPlan.GetTotalPlatforms())
	return nil
}

// lastLines returns the last n lines of output, indented for the failure
// summary.
func lastLines(output string, n int) string {
	output = strings.TrimSpace(output)
	if output == "" {
		return ""
	}
	lines := strings.Split(output, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return "      " + strings.Join(lines, "\n      ")
}
