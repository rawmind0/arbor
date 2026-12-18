package plan

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rawmind0/arbor/internal/builder"
)

// FormatVersion is the version of the plan file format, recorded in every
// plan's metadata. A saved plan is loaded only when its version matches: an
// older plan lacks fields the executor relies on (e.g. depends_on).
const FormatVersion = "2"

// BuildPlan represents a complete build execution plan
// It contains multiple queues that can run in parallel
type BuildPlan struct {
	Metadata PlanMetadata `json:"metadata" yaml:"metadata"`
	Queues   []Queue      `json:"queues" yaml:"queues"` // Multiple queues that can run in parallel
	// Login is a one-time registry login run before any build (see
	// builder.Builder.LoginCommand).
	Login []builder.Step `json:"login,omitempty" yaml:"login,omitempty"`
}

// Queue represents an independent build pipeline from a single source
// Queues can run in parallel, batches within a queue run sequentially
type Queue struct {
	ID       string         `json:"id" yaml:"id"`                                 // Source identifier (e.g., "main", "databases")
	Batches  []Batch        `json:"batches" yaml:"batches"`                       // Sequential batches for this queue
	Commands []BuildCommand `json:"commands,omitempty" yaml:"commands,omitempty"` // All commands in this queue
}

// PlanMetadata contains metadata about the plan
type PlanMetadata struct {
	Version     string    `json:"version" yaml:"version"`
	Generated   time.Time `json:"generated" yaml:"generated"`
	ConfigFile  string    `json:"config_file" yaml:"config_file"`
	Builder     string    `json:"builder" yaml:"builder"`
	Push        bool      `json:"push" yaml:"push"`                           // images are pushed (else loaded locally)
	SBOM        bool      `json:"sbom" yaml:"sbom"`                           // images get an SBOM attestation
	DryRun      bool      `json:"dry_run,omitempty" yaml:"dry_run,omitempty"` // mock commands: nothing is built
	GitInfo     *GitInfo  `json:"git_info,omitempty" yaml:"git_info,omitempty"`
	ChangedOnly bool      `json:"changed_only" yaml:"changed_only"`
	// RepoPaths: the plan's paths (Dockerfiles, build contexts, in the steps
	// too) are relative to the git repository root, and its steps run there,
	// so a saved plan works from any directory of any checkout. Without git
	// they are relative to the directory the plan was made in.
	RepoPaths   bool          `json:"repo_paths,omitempty" yaml:"repo_paths,omitempty"`
	TotalImages int           `json:"total_images" yaml:"total_images"`
	Workers     int           `json:"workers" yaml:"workers"`
	TaskTimeout time.Duration `json:"task_timeout" yaml:"task_timeout"` // Time limit for each image's build (all of its steps)
}

// GitInfo contains git repository information
type GitInfo struct {
	Branch  string `json:"branch,omitempty" yaml:"branch,omitempty"`
	Commit  string `json:"commit,omitempty" yaml:"commit,omitempty"`
	IsClean bool   `json:"is_clean" yaml:"is_clean"`
	BaseRef string `json:"base_ref,omitempty" yaml:"base_ref,omitempty"`
}

// BuildCommand represents a single build command to execute
type BuildCommand struct {
	// Unique identifier for this command
	ID string `json:"id" yaml:"id"`

	// Identification
	ImageName    string `json:"image_name" yaml:"image_name"`
	ImageTag     string `json:"image_tag" yaml:"image_tag"`
	Architecture string `json:"architecture" yaml:"architecture"` // comma-joined platforms; empty: the builder's own platform

	// DependsOn is the ImageTag of the command in the same queue that builds
	// this image's parent: it runs only once that one has been built. Empty
	// for a root, or when the parent is not part of the plan (changed-only).
	DependsOn string `json:"depends_on,omitempty" yaml:"depends_on,omitempty"`

	// Paths
	DockerfilePath string `json:"dockerfile_path" yaml:"dockerfile_path"`
	BuildContext   string `json:"build_context" yaml:"build_context"`

	// Steps build the image, in order (build and, with push, push).
	Steps []builder.Step `json:"steps" yaml:"steps"`

	// OnlyIfMissing marks an unchanged parent that a --changed-only plan
	// needs: it runs only when an image built on it asks for it (see
	// Executor), and is built only when none of these checks succeeds (its tag
	// is missing: see builder.Builder.AvailableSteps). Otherwise the existing
	// image is used and counts as built for its children.
	OnlyIfMissing []builder.Step `json:"only_if_missing,omitempty" yaml:"only_if_missing,omitempty"`

	// Build configuration
	BuildArgs map[string]string `json:"build_args,omitempty" yaml:"build_args,omitempty"`
	Labels    map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
}

// LoadFromFile loads a build plan from a file
func LoadFromFile(path string) (*BuildPlan, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read plan file: %w", err)
	}

	// JSON first: it encodes task_timeout as nanoseconds, which yaml.v3
	// refuses to decode into a time.Duration.
	plan := &BuildPlan{}
	if jsonErr := json.Unmarshal(data, plan); jsonErr != nil {
		plan = &BuildPlan{}
		if err := yaml.Unmarshal(data, plan); err != nil {
			return nil, fmt.Errorf("failed to parse plan file as JSON or YAML: %w", err)
		}
	}
	if plan.Metadata.Version != FormatVersion {
		return nil, fmt.Errorf("plan %s has format version %q, this arbor reads %q: generate it again with `arbor plan --output`",
			path, plan.Metadata.Version, FormatVersion)
	}
	return plan, nil
}

// SaveToFile saves the build plan to a file
func (p *BuildPlan) SaveToFile(path string, format string) error {
	var data []byte
	var err error

	switch format {
	case "json":
		data, err = json.MarshalIndent(p, "", "  ")
	case "yaml", "yml":
		data, err = yaml.Marshal(p)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}

	if err != nil {
		return fmt.Errorf("failed to marshal plan: %w", err)
	}

	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("failed to write plan file: %w", err)
	}

	return nil
}

// Validate checks if the plan is valid
func (p *BuildPlan) Validate() error {
	if p.Metadata.Version == "" {
		return fmt.Errorf("plan version is required")
	}

	if len(p.Queues) == 0 {
		return fmt.Errorf("plan must have at least one queue")
	}

	totalCommands := 0
	for qIdx, queue := range p.Queues {
		if queue.ID == "" {
			return fmt.Errorf("queue %d: ID is required", qIdx)
		}

		for i, cmd := range queue.Commands {
			if err := cmd.Validate(); err != nil {
				return fmt.Errorf("queue %s command %d: %w", queue.ID, i, err)
			}
		}
		totalCommands += len(queue.Commands)
	}

	if totalCommands == 0 {
		return fmt.Errorf("plan must have at least one command")
	}

	return nil
}

// Validate checks if a build command is valid
func (c *BuildCommand) Validate() error {
	if c.ID == "" {
		return fmt.Errorf("command ID is required")
	}

	if c.ImageName == "" {
		return fmt.Errorf("image name is required")
	}

	if c.ImageTag == "" {
		return fmt.Errorf("image tag is required")
	}

	if len(c.Steps) == 0 {
		return fmt.Errorf("steps are required")
	}
	for i, step := range c.Steps {
		if len(step.Args) == 0 {
			return fmt.Errorf("step %d has no command", i+1)
		}
	}

	if c.DockerfilePath == "" {
		return fmt.Errorf("dockerfile path is required")
	}

	return nil
}

// Batch represents a group of independent tasks that can run in parallel
// Each batch corresponds to a graph level and must complete before the next batch starts
type Batch struct {
	Tasks []string `json:"tasks" yaml:"tasks"` // Image tags that can be built in parallel
}

// GetTotalCommands returns the total number of commands across all queues
func (p *BuildPlan) GetTotalCommands() int {
	total := 0
	for _, queue := range p.Queues {
		total += len(queue.Commands)
	}
	return total
}

// GetTotalBatches returns the total number of batches across all queues
func (p *BuildPlan) GetTotalBatches() int {
	total := 0
	for _, queue := range p.Queues {
		total += len(queue.Batches)
	}
	return total
}

// NativePlatform is how a command without architectures is shown: it builds
// for the builder's own platform (no --platform).
const NativePlatform = "native"

// PlatformLabel returns the command's platforms for display (NativePlatform
// when none are set).
func (c BuildCommand) PlatformLabel() string {
	if strings.TrimSpace(c.Architecture) == "" {
		return NativePlatform
	}
	return c.Architecture
}

// PlatformCount returns the number of target platforms this command builds,
// derived from its comma-joined Architecture field (one image, many platforms).
func (c *BuildCommand) PlatformCount() int {
	if strings.TrimSpace(c.Architecture) == "" {
		return 1
	}
	n := 0
	for _, p := range strings.Split(c.Architecture, ",") {
		if strings.TrimSpace(p) != "" {
			n++
		}
	}
	if n == 0 {
		return 1
	}
	return n
}

// LocalLoadNeed returns why running the plan needs Docker's containerd image
// store, or "" when it doesn't. Without push, docker loads every image into the
// local store, and the classic store can't hold several platforms of one image
// or an SBOM attestation (docker fails the build).
func (p *BuildPlan) LocalLoadNeed() string {
	if p.Metadata.Builder != builder.BuilderDocker || p.Metadata.Push {
		return ""
	}
	if p.Metadata.SBOM {
		return "loading SBOM attestations"
	}
	for _, queue := range p.Queues {
		for i := range queue.Commands {
			if c := &queue.Commands[i]; c.PlatformCount() > 1 {
				return fmt.Sprintf("loading multi-platform image %s", c.ImageTag)
			}
		}
	}
	return ""
}

// GetTotalPlatforms returns the total number of platform builds across all
// commands. Each image is built once for all its platforms, so this is the sum
// of every command's platform count (always >= GetTotalCommands).
func (p *BuildPlan) GetTotalPlatforms() int {
	total := 0
	for _, queue := range p.Queues {
		for i := range queue.Commands {
			total += queue.Commands[i].PlatformCount()
		}
	}
	return total
}
