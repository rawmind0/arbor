// Package cmd is arbor's command line: validate, plan, build and version.
package cmd

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/internal/logging"
)

// versionInfo is what `arbor version` and `arbor --version` report (see
// SetVersion).
var versionInfo = versionString("dev", "", "")

// SetVersion sets what `arbor version` and `arbor --version` report: the
// release version, and the commit and date it was built from (set by the
// release build; empty for a development build).
func SetVersion(version, commit, date string) {
	versionInfo = versionString(version, commit, date)
}

func versionString(version, commit, date string) string {
	var details []string
	if commit != "" {
		details = append(details, "commit "+commit)
	}
	if date != "" {
		details = append(details, "built "+date)
	}
	details = append(details, runtime.GOOS+"/"+runtime.GOARCH)
	return version + " (" + strings.Join(details, ", ") + ")"
}

// Execute runs the command line with the process arguments.
func Execute() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

// globalOptions are the flags every command takes.
type globalOptions struct {
	configFile string
	logLevel   *logging.LevelFlag
}

// newRootCmd returns the command tree, with fresh flags.
func newRootCmd() *cobra.Command {
	g := &globalOptions{logLevel: logging.NewLevelFlag(logging.DefaultLevel())}
	root := &cobra.Command{
		Use:   "arbor",
		Short: "A tool to manage Docker hierarchy builds",
		Long: `Arbor manages Docker image hierarchies with dependency-aware builds,
multi-architecture support, and parallel execution capabilities.`,
		Version: versionInfo,
		// Configure the logger from --log-level before any command runs.
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			logging.Configure(g.logLevel.Level())
			// The flags parsed, so a failure from here on is the command's own
			// (invalid Dockerfile, missing bump, ...): print the error without
			// the usage text, which is only useful for a wrong flag or argument.
			cmd.SilenceUsage = true
		},
	}
	root.PersistentFlags().StringVar(&g.configFile, "config", "config.yaml", "config file")
	root.PersistentFlags().Var(g.logLevel, "log-level",
		fmt.Sprintf("log level: %s (env: %s)", logging.LevelsHelp, logging.EnvLevel))

	root.AddCommand(newVersionCmd(), newValidateCmd(g), newPlanCmd(g), newBuildCmd(g))
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the arbor version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			printLine(cmd.OutOrStdout(), "arbor "+versionInfo)
		},
	}
}

// sourceOptions are the flags that choose the images and the changes they are
// checked against (validate, plan and build).
type sourceOptions struct {
	sources []string
	baseRef string
}

func (o *sourceOptions) register(fs *pflag.FlagSet) {
	fs.StringSliceVar(&o.sources, "sources", nil, "glob patterns for additional image source files")
	fs.StringVar(&o.baseRef, "base-ref", "", "git reference changes are measured from (default: master, then main)")
}

// planOptions are the flags that shape a generated plan (plan and build).
type planOptions struct {
	sourceOptions
	changedOnly, push, sbom, skipVersionCheck bool
	dryRun, withErrors                        bool
	taskTimeout                               string
}

// planOnlyFlags are planOptions' flags: with build --plan, the saved plan
// already fixed them.
var planOnlyFlags = []string{"changed-only", "base-ref", "sources", "push", "sbom", "skip-version-check", "dry-run", "with-errors"}

func (o *planOptions) register(fs *pflag.FlagSet) {
	o.sourceOptions.register(fs)
	fs.BoolVar(&o.changedOnly, "changed-only", false, "only the images changed since --base-ref, and their children (requires git)")
	fs.BoolVar(&o.push, "push", false, "push each image to the registry instead of keeping it local (requires config.registry.owner)")
	fs.BoolVar(&o.sbom, "sbom", false, "attach an SBOM attestation to every image (docker only; without push needs the containerd image store)")
	fs.BoolVar(&o.skipVersionCheck, "skip-version-check", false, "skip the version consistency check")
	fs.StringVar(&o.taskTimeout, "task-timeout", "", "time limit for each image's build, all of its steps (default 30m; e.g. 45m, 1h)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print each command instead of running it")
	fs.BoolVar(&o.withErrors, "with-errors", false, "with --dry-run, simulate failures (the same images fail every run)")
}

// overrides maps the flags the user set into a partial config (see
// config.LoadConfig): flags win over the file, unset ones leave it as is.
func (o *planOptions) overrides(flags *pflag.FlagSet) map[string]any {
	c := map[string]any{}
	set := func(flag, key string, value any) {
		if flags.Changed(flag) {
			c[key] = value
		}
	}
	set("changed-only", "changed_only", o.changedOnly)
	set("push", "push", o.push)
	set("sbom", "sbom", o.sbom)
	set("skip-version-check", "skip_version_check", o.skipVersionCheck)
	set("task-timeout", "task_timeout", o.taskTimeout)
	return c
}

// mode is the builder mode the flags ask for, set on the loaded config
// (config.ConfigSection.Mode is not a file setting).
func (o *planOptions) mode() string {
	switch {
	case o.dryRun && o.withErrors:
		return string(builder.ModeMockError)
	case o.dryRun:
		return string(builder.ModeMock)
	default:
		return string(builder.ModeNormal)
	}
}

// loadConfig loads the config file with the command's flags applied (c: the
// partial config from them) and the --sources files.
func loadConfig(cmd *cobra.Command, g *globalOptions, o *sourceOptions, c map[string]any) (*config.Config, error) {
	if cmd.Flags().Changed("base-ref") {
		c["base_ref"] = o.baseRef
	}
	var overrides map[string]any
	if len(c) > 0 {
		overrides = map[string]any{"config": c}
	}
	cfg, err := config.LoadConfig(g.configFile, overrides)
	if err != nil {
		return nil, err
	}
	if len(o.sources) > 0 {
		if err := cfg.LoadAdditionalImages(g.configFile, o.sources); err != nil {
			return nil, fmt.Errorf("failed to load additional images: %w", err)
		}
	}
	return cfg, nil
}

// printf and printLine write a command's output. A failed write to the
// terminal has nowhere better to be reported, so its error is dropped.
func printf(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}

func printLine(w io.Writer, a ...any) {
	_, _ = fmt.Fprintln(w, a...)
}
