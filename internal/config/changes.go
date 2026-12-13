package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"github.com/rawmind0/arbor/internal/git"
)

// ChangeDetector handles detection of changes in configuration and Dockerfiles
type ChangeDetector struct {
	gitClient *git.Client
	config    *Config
}

// NewChangeDetector creates a new change detector
func NewChangeDetector(cfg *Config, workDir string) *ChangeDetector {
	return &ChangeDetector{
		gitClient: git.NewClient(workDir),
		config:    cfg,
	}
}

// DetectChanges marks the images changed since the config's base ref (see
// ImageChanges); outside git, or without commits, every image.
func (cd *ChangeDetector) DetectChanges() error {
	// If not in a git repo, mark all images as changed
	if !cd.gitClient.IsGitRepo() {
		log.Info().Msg("not in a git repository - building all images")
		cd.markAllImagesChanged()
		return nil
	}

	// If no commits exist, mark all images as changed
	if !cd.gitClient.HasCommits() {
		log.Info().Msg("no commits found - building all images")
		cd.markAllImagesChanged()
		return nil
	}

	// Changed files since the branch split from the base ref (default
	// master, then main), including uncommitted changes. The version check
	// measures from the same point, so both always agree.
	base, changedFiles, err := cd.config.ChangedFiles()
	if err != nil {
		return err // the caller says what failed (plan.Resolve: "failed to detect changes")
	}

	if len(changedFiles) == 0 {
		log.Info().Msg("no changes detected")
		return nil
	}

	log.Info().Int("count", len(changedFiles)).Msg("detected changed files")

	// Analyze changed files and mark affected images
	return cd.analyzeChangedFiles(base, changedFiles)
}

// markAllImagesChanged marks every image, in every source, as changed
func (cd *ChangeDetector) markAllImagesChanged() {
	for _, img := range cd.config.allImages() {
		img.Changed = true
	}
}

// analyzeChangedFiles marks the images changed since base (see ImageChanges);
// children are rebuilt through the graph's dependents.
func (cd *ChangeDetector) analyzeChangedFiles(base string, changedFiles []string) error {
	changes, err := cd.ImageChanges(base, changedFiles, false)
	if err != nil {
		return err
	}
	for img, reason := range changes {
		img.Changed = true
		log.Debug().Str("image", img.Name).Str("reason", reason).Msg("image changed")
	}
	return nil
}

// commandDefaults are the `config:` keys that only set how arbor runs: they
// don't change what is built, so changing them rebuilds nothing.
var commandDefaults = []string{"workers", "skip_version_check", "changed_only", "base_ref", "version_increment", "task_timeout"}

// deliverySettings are the `config:` keys that change where an image goes,
// not what is in it: changing them rebuilds every image (to deliver it), but
// requires no version bump.
var deliverySettings = []string{"push", "registry"}

// ImageChanges returns the images changed since base, given the files changed
// since then (see git ChangedSince), each with the reason. This one definition
// serves both --changed-only (what to rebuild) and the version check (what
// needs a bump):
//
//   - a change in an image's Dockerfile folder (see Config.ChangedImages)
//   - a change in its entry in the config file or a --sources file (version,
//     args, labels, base_image, parent, ...), compared with the file at base;
//     comments and formatting don't count
//   - a change in the config file's global settings (except the command
//     defaults) changes every image, in every source; one outside `images` in
//     a --sources file changes that source's images
//   - a source file that didn't exist at base: all its images are new
//
// With forVersions, the changes that leave an image's content as it was don't
// count: its own version (bumping it is the fix) and the delivery settings.
// Children are not included: they follow their parent (the version cascade,
// the graph's dependents for --changed-only).
func (cd *ChangeDetector) ImageChanges(base string, files []string, forVersions bool) (map[*ImageConfig]string, error) {
	out := map[*ImageConfig]string{}
	set := func(img *ImageConfig, reason string) {
		if _, ok := out[img]; !ok {
			out[img] = reason
		}
	}

	for img, file := range cd.config.ChangedImages(files) {
		if file == cd.config.RepoPath(img.GetDockerfilePath(cd.config.DockerfilesDir())) {
			set(img, fmt.Sprintf("Dockerfile %s has been modified", file))
		} else {
			set(img, fmt.Sprintf("%s (in its Dockerfile folder) has been modified", file))
		}
	}

	ignoreSettings, ignoreFields := commandDefaults, []string(nil)
	if forVersions {
		ignoreSettings = append(slices.Clone(commandDefaults), deliverySettings...)
		ignoreFields = []string{"version"}
	}
	changed := make(map[string]bool, len(files))
	for _, f := range files {
		changed[path.Clean(f)] = true
	}
	for _, id := range cd.config.SourceIDs() {
		source := cd.config.Sources[id]
		if source.Path == "" || !changed[cd.config.RepoPath(source.Path)] {
			continue
		}
		d, err := cd.diffSource(base, source.Path, id == MainSource, ignoreSettings, ignoreFields)
		if err != nil {
			return nil, err
		}
		switch {
		case d.isNew:
			walkImages(source.Images, func(img *ImageConfig) { set(img, source.Path+" is new") })
		case len(d.settings) > 0:
			reason := fmt.Sprintf("%s changed in %s", strings.Join(d.settings, ", "), source.Path)
			if id == MainSource {
				log.Info().Str("file", source.Path).Strs("settings", d.settings).Msg("global configuration changed: it changes every image")
				for _, img := range cd.config.allImages() {
					set(img, reason)
				}
			} else {
				walkImages(source.Images, func(img *ImageConfig) { set(img, reason) })
			}
		}
		walkImages(source.Images, func(img *ImageConfig) {
			if fields, ok := d.images[img.Name]; ok {
				set(img, fmt.Sprintf("its %s changed in %s", strings.Join(fields, ", "), source.Path))
			}
		})
	}
	return out, nil
}

// sourceDiff is how a source file differs from its content at base.
type sourceDiff struct {
	isNew    bool                // the file did not exist at base
	settings []string            // changed settings outside `images` (sorted, e.g. "config.labels")
	images   map[string][]string // image name -> its changed fields (sorted), for changed or new entries
}

// diffSource compares a source file on disk with its content at base,
// ignoring the `config:` keys in ignoreSettings (config file only) and the
// image fields in ignoreFields.
func (cd *ChangeDetector) diffSource(base, file string, isMain bool, ignoreSettings, ignoreFields []string) (sourceDiff, error) {
	current, err := os.ReadFile(file)
	if err != nil {
		return sourceDiff{}, fmt.Errorf("failed to read %s: %w", file, err)
	}
	old, err := cd.gitClient.ShowFile(base, cd.config.RepoPath(file))
	if errors.Is(err, os.ErrNotExist) {
		return sourceDiff{isNew: true}, nil
	}
	if err != nil {
		return sourceDiff{}, err
	}

	before, err := parseSource(old)
	if err != nil {
		return sourceDiff{}, fmt.Errorf("failed to parse %s at %s: %w", file, base, err)
	}
	after, err := parseSource(current)
	if err != nil {
		return sourceDiff{}, fmt.Errorf("failed to parse %s: %w", file, err)
	}

	d := sourceDiff{
		settings: changedKeys(settings(before, isMain, ignoreSettings), settings(after, isMain, ignoreSettings), nil),
		images:   map[string][]string{},
	}
	beforeEntries, afterEntries := map[string]map[string]any{}, map[string]map[string]any{}
	flattenEntries(before["images"], "", beforeEntries)
	flattenEntries(after["images"], "", afterEntries)
	for name, entry := range afterEntries {
		// A name includes its parents' keys, so an entry moved under another
		// parent is a new name: a new entry, never a changed one.
		prev, existed := beforeEntries[name]
		fields := changedKeys(prev, entry, ignoreFields)
		if !existed && len(fields) == 0 {
			fields = []string{"entry"} // a new entry with only ignored fields
		}
		if len(fields) > 0 {
			d.images[name] = fields
		}
	}
	return d, nil
}

// changedKeys returns the sorted keys whose values differ between before and
// after (present in only one of them included), except those in ignore.
func changedKeys(before, after map[string]any, ignore []string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range []map[string]any{before, after} {
		for k := range m {
			if !seen[k] && !slices.Contains(ignore, k) && !reflect.DeepEqual(before[k], after[k]) {
				keys = append(keys, k)
			}
			seen[k] = true
		}
	}
	slices.Sort(keys)
	return keys
}

// settings returns a parsed source file's settings outside `images`, flattened
// one level for the config file's `config:` section ("config.labels"), without
// the keys in ignore.
func settings(doc map[string]any, isMain bool, ignore []string) map[string]any {
	out := map[string]any{}
	for k, v := range doc {
		if k == "images" {
			continue
		}
		if section, ok := v.(map[string]any); ok && k == "config" && isMain {
			for sk, sv := range section {
				if !slices.Contains(ignore, sk) {
					out["config."+sk] = sv
				}
			}
			continue
		}
		out[k] = v
	}
	return out
}

// flattenEntries collects every image of a parsed `images` tree by full name
// (see NameSeparator), each with its own fields (without its children); parent
// is the full name of the tree's parent ("" for the top level).
func flattenEntries(images any, parent string, out map[string]map[string]any) {
	tree, _ := images.(map[string]any)
	for key, v := range tree {
		name := key
		if parent != "" {
			name = parent + NameSeparator + key
		}
		fields := map[string]any{}
		node, _ := v.(map[string]any)
		for k, fv := range node {
			if k != "images" {
				fields[k] = fv
			}
		}
		out[name] = fields
		flattenEntries(node["images"], name, out)
	}
}

// parseSource parses a source file for comparison: mappings and sequences as
// map[string]any and []any, with aliases and merge keys (<<) resolved as the
// config loader resolves them. A scalar is its text as written (quotes
// aside), which is what the config's string fields (version, args, labels,
// ...) receive: decoding it as YAML would make 3.1 and 3.10 equal numbers, and
// "20" and 20 different. Booleans and nulls keep their value (true == True).
func parseSource(data []byte) (map[string]any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return map[string]any{}, nil
	}
	m, _ := yamlValue(doc.Content[0]).(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// yamlValue converts a YAML node (see parseSource).
func yamlValue(n *yaml.Node) any {
	switch n.Kind {
	case yaml.AliasNode:
		return yamlValue(n.Alias)
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return yamlValue(n.Content[0])
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, item := range n.Content {
			list[i] = yamlValue(item)
		}
		return list
	case yaml.MappingNode:
		m := map[string]any{}
		var merged []map[string]any // merge keys' mappings, the first one winning
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			if key.Tag == "!!merge" {
				switch v := yamlValue(value).(type) {
				case map[string]any:
					merged = append(merged, v)
				case []any:
					for _, item := range v {
						if mm, ok := item.(map[string]any); ok {
							merged = append(merged, mm)
						}
					}
				}
				continue
			}
			m[key.Value] = yamlValue(value)
		}
		for _, mm := range merged {
			for k, v := range mm {
				if _, ok := m[k]; !ok {
					m[k] = v
				}
			}
		}
		return m
	default: // scalar
		switch n.ShortTag() {
		case "!!null":
			return nil
		case "!!bool":
			var b bool
			if n.Decode(&b) == nil {
				return b
			}
		}
		return n.Value
	}
}

// GetGitStatus returns a summary of the git repository status
func (cd *ChangeDetector) GetGitStatus() map[string]interface{} {
	status := make(map[string]interface{})

	status["is_git_repo"] = cd.gitClient.IsGitRepo()
	status["has_commits"] = cd.gitClient.HasCommits()

	if cd.gitClient.IsGitRepo() {
		if branch, err := cd.gitClient.GetCurrentBranch(); err == nil {
			status["current_branch"] = branch
		}

		if clean, err := cd.gitClient.IsCleanWorkingTree(); err == nil {
			status["is_clean"] = clean
		}

		if workDir, err := cd.gitClient.GetWorkingDirectory(); err == nil {
			status["work_dir"] = workDir
		}
	}

	return status
}
