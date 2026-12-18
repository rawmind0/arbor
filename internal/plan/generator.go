package plan

import (
	"fmt"
	"strings"
	"time"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/internal/git"
	"github.com/rawmind0/arbor/internal/graph"
)

// Generator creates build plans from a validated configuration: one queue per
// source (the config file's images and each --sources file), each built from
// that source's own dependency graph.
type Generator struct {
	config    *config.Config
	gitClient *git.Client
	revision  string // HEAD commit (+"-dirty"), for the revision label ("" without a commit)
	repoPaths bool   // paths relative to the repository root (see PlanMetadata.RepoPaths)
}

// NewGenerator creates a new plan generator
func NewGenerator(cfg *config.Config) *Generator {
	return &Generator{
		config:    cfg,
		gitClient: git.NewClient("."),
	}
}

// Generate creates a build plan for every image of every source.
func (g *Generator) Generate() (*BuildPlan, error) {
	return g.generate(false)
}

// GenerateChanged creates a build plan for the images marked as changed (see
// config.ChangeDetector) plus everything that depends on them, in every source.
func (g *Generator) GenerateChanged() (*BuildPlan, error) {
	return g.generate(true)
}

// generate builds one queue per source, in config.SourceIDs order. With
// changedOnly, each queue holds the changed images and their dependents, plus
// the unchanged parents they build FROM, each built only when needed and
// missing (see BuildCommand.OnlyIfMissing).
func (g *Generator) generate(changedOnly bool) (*BuildPlan, error) {
	bld, err := builder.GetBuilder(g.config.Config.Builder, g.builderMode())
	if err != nil {
		return nil, err
	}
	gitInfo, err := g.gitInfo()
	if err != nil {
		return nil, err
	}
	g.revision = revision(gitInfo)
	g.repoPaths = g.gitClient.IsGitRepo() // before createMetadata: it records paths too
	plan := &BuildPlan{
		Metadata: g.createMetadata(changedOnly, gitInfo),
		Queues:   []Queue{},
	}

	totalImages := 0
	for _, sourceID := range g.config.SourceIDs() {
		sourceGraph := graph.NewGraph(g.config, sourceID)
		sourceGraph.Build()

		nodes := sourceGraph.GetBuildOrder()
		var ifMissing map[*graph.Node]bool
		if changedOnly {
			nodes = sourceGraph.GetAffectedNodes(sourceGraph.GetChangedNodes())
			nodes, ifMissing = withNeededParents(sourceGraph, nodes)
		}
		if len(nodes) == 0 {
			continue
		}

		plan.Queues = append(plan.Queues, g.buildSourceQueue(bld, sourceID, sourceGraph, nodes, ifMissing))
		totalImages += len(nodes)
	}

	plan.Metadata.TotalImages = totalImages
	// Log in whenever credentials are given, push or not: a build may pull a
	// parent from the registry (one --changed-only doesn't rebuild). Without
	// REGISTRY_USERNAME the step keeps the credentials already configured.
	plan.Login = []builder.Step{bld.LoginCommand(g.config.Config.Registry.URL)}
	return plan, nil
}

// gitInfo reads the repository state the plan records and labels images with:
// branch, HEAD commit and whether the working tree is clean. Outside a git
// repository, or in one without commits, there is no commit to describe, so it
// returns nil. Any other git failure is an error: the plan must not record (or
// label images with) a wrong state.
func (g *Generator) gitInfo() (*GitInfo, error) {
	if !g.gitClient.IsGitRepo() || !g.gitClient.HasCommits() {
		return nil, nil
	}
	branch, err := g.gitClient.GetCurrentBranch()
	if err != nil {
		return nil, fmt.Errorf("git info: %w", err)
	}
	commit, err := g.gitClient.HeadCommit()
	if err != nil {
		return nil, fmt.Errorf("git info: %w", err)
	}
	clean, err := g.gitClient.IsCleanWorkingTree()
	if err != nil {
		return nil, fmt.Errorf("git info: %w", err)
	}
	// The ref changes are measured from, when there is one (a full plan
	// doesn't need it, so a repository without master/main is fine).
	baseRef, _ := g.gitClient.ResolveBaseRef(g.config.Config.BaseRef)
	return &GitInfo{Branch: branch, Commit: commit, IsClean: clean, BaseRef: baseRef}, nil
}

// revision is the revision label value: the HEAD commit, with "-dirty" when the
// working tree has uncommitted changes ("" without git info).
func revision(info *GitInfo) string {
	switch {
	case info == nil:
		return ""
	case !info.IsClean:
		return info.Commit + "-dirty"
	default:
		return info.Commit
	}
}

// builderMode returns the configured builder mode (defaulting to normal).
func (g *Generator) builderMode() builder.BuilderMode {
	mode := builder.BuilderMode(g.config.Config.Mode)
	if mode == "" {
		mode = builder.ModeNormal
	}
	return mode
}

// withNeededParents adds to a changed-only selection the unchanged parents it
// builds FROM (see graph.GetNeededParents), returning them all in build order
// and which ones were added.
func withNeededParents(sourceGraph *graph.Graph, nodes []*graph.Node) ([]*graph.Node, map[*graph.Node]bool) {
	needed := sourceGraph.GetNeededParents(nodes)
	if len(needed) == 0 {
		return nodes, nil
	}
	selected := make(map[*graph.Node]bool, len(nodes)+len(needed))
	ifMissing := make(map[*graph.Node]bool, len(needed))
	for _, node := range nodes {
		selected[node] = true
	}
	for _, node := range needed {
		selected[node], ifMissing[node] = true, true
	}
	var all []*graph.Node
	for _, node := range sourceGraph.GetBuildOrder() {
		if selected[node] {
			all = append(all, node)
		}
	}
	return all, ifMissing
}

// buildSourceQueue builds one queue for a source: one command per image, batches
// by graph level. Each image command handles all of its architectures.
func (g *Generator) buildSourceQueue(bld builder.Builder, id string, sourceGraph *graph.Graph, nodes []*graph.Node, ifMissing map[*graph.Node]bool) Queue {
	planned := make(map[*graph.Node]bool, len(nodes))
	for _, node := range nodes {
		planned[node] = true
	}
	commands := make([]BuildCommand, 0, len(nodes))
	for _, node := range nodes {
		cmd := g.createBuildCommand(bld, sourceGraph, node)
		if len(node.Dependencies) > 0 && planned[node.Dependencies[0]] {
			cmd.DependsOn = node.Dependencies[0].ImageTag
		}
		if ifMissing[node] {
			cmd.OnlyIfMissing = bld.AvailableSteps(cmd.ImageTag, g.config.Config.Push)
		}
		commands = append(commands, cmd)
	}
	return Queue{ID: id, Batches: g.createBatches(nodes), Commands: commands}
}

// createBuildCommand creates the step sequence for one image: one build for all
// of its architectures, kept locally or (with push) pushed to the registry.
func (g *Generator) createBuildCommand(bld builder.Builder, sourceGraph *graph.Graph, node *graph.Node) BuildCommand {
	img := node.Image
	reg := g.config.Config.Registry
	cmd := BuildCommand{
		ID:             img.Name,
		ImageName:      img.Name,
		ImageTag:       node.ImageTag, // canonical [url/]owner/name:version
		Architecture:   strings.Join(img.Architectures, ","),
		DockerfilePath: g.planPath(img.GetDockerfilePath(g.config.DockerfilesDir())),
		BuildContext:   g.planPath(img.GetBuildContext(g.config.DockerfilesDir())),
		BuildArgs:      buildArgs(sourceGraph, node),
		Labels:         g.mergeLabels(img, sourceGraph.GetParentImageTag(node)),
	}

	opts := builder.BuildOptions{
		ImageTag:       reg.Tag(img.Name, img.Version),
		DockerfilePath: cmd.DockerfilePath,
		BuildContext:   cmd.BuildContext,
		Platforms:      img.Architectures,
		Push:           g.config.Config.Push,
		SBOM:           g.config.Config.SBOM,
		BuildArgs:      cmd.BuildArgs,
		Labels:         cmd.Labels,
	}

	cmd.Steps = bld.BuildSteps(opts)
	return cmd
}

// planPath returns a path (relative to the working directory) as the plan
// records it: relative to the repository root in a git repository (see
// PlanMetadata.RepoPaths), else as is.
func (g *Generator) planPath(p string) string {
	if g.repoPaths {
		return g.config.RepoPath(p)
	}
	return p
}

// buildArgs returns the image's configured build args plus BASE, the image its
// Dockerfile builds FROM: the parent's canonical tag for a child, base_image for
// a root. A root without base_image gets no BASE, so the Dockerfile's own
// `ARG BASE=<default>` (or hardcoded FROM) applies — an empty --build-arg would
// override that default. img.Args is copied, never mutated.
func buildArgs(sourceGraph *graph.Graph, node *graph.Node) map[string]string {
	args := make(map[string]string, len(node.Image.Args)+1)
	for k, v := range node.Image.Args {
		args[k] = v
	}
	if base := sourceGraph.GetParentImageTag(node); base != "" {
		args[config.BaseArg] = base
	}
	return args
}

// createBatches groups nodes by execution level into batches
// Each batch contains tasks that can run in parallel (same graph level)
func (g *Generator) createBatches(nodes []*graph.Node) []Batch {
	// Find max level
	maxLevel := 0
	for _, node := range nodes {
		if node.Level > maxLevel {
			maxLevel = node.Level
		}
	}

	// Group by level into batches
	levels := make([][]string, maxLevel+1)
	for _, node := range nodes {
		levels[node.Level] = append(levels[node.Level], node.ImageTag)
	}

	// Convert to batches, removing empty ones
	result := []Batch{}
	for _, level := range levels {
		if len(level) > 0 {
			result = append(result, Batch{Tasks: level})
		}
	}

	return result
}

// createMetadata creates plan metadata; gitInfo is nil outside git (see gitInfo).
func (g *Generator) createMetadata(changedOnly bool, gitInfo *GitInfo) PlanMetadata {
	return PlanMetadata{
		Version:     FormatVersion,
		Generated:   time.Now(),
		ConfigFile:  g.planPath(g.config.Path),
		Builder:     g.config.Config.Builder,
		Push:        g.config.Config.Push,
		SBOM:        g.config.Config.SBOM,
		DryRun:      g.builderMode() != builder.ModeNormal,
		ChangedOnly: changedOnly,
		RepoPaths:   g.repoPaths,
		Workers:     g.config.Config.Workers,
		TaskTimeout: g.config.GetTaskTimeout(),
		GitInfo:     gitInfo,
	}
}

// The standard OCI labels arbor sets on every image (see the OCI image spec's
// annotations): its name, its version, the image it is built FROM and, inside
// a git repository, the commit it is built from (with "-dirty" when the
// working tree has uncommitted changes).
const (
	TitleLabel    = "org.opencontainers.image.title"
	VersionLabel  = "org.opencontainers.image.version"
	BaseNameLabel = "org.opencontainers.image.base.name"
	RevisionLabel = "org.opencontainers.image.revision"
)

// mergeLabels merges the global and the image's own labels, then sets the
// standard ones (see TitleLabel); base is the image it is built FROM ("" for
// none).
func (g *Generator) mergeLabels(img *config.ImageConfig, base string) map[string]string {
	merged := make(map[string]string)

	// Start with global labels
	for k, v := range g.config.Config.Labels {
		merged[k] = v
	}

	// Add image-specific labels
	for k, v := range img.Labels {
		merged[k] = v
	}

	merged[TitleLabel] = img.Name
	merged[VersionLabel] = img.Version
	if base != "" {
		merged[BaseNameLabel] = base
	}
	if g.revision != "" {
		merged[RevisionLabel] = g.revision
	}

	return merged
}
