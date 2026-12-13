package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/git"
)

// DefaultTaskTimeout is the time limit for one image's build (all of its
// steps) when task_timeout is not set. Multi-arch builds under emulation are
// slow, so it is generous.
const DefaultTaskTimeout = 30 * time.Minute

// BaseArg is the build argument every Dockerfile declares (`ARG BASE` before its
// first FROM) and uses as its final stage's base image. arbor injects the parent
// image through it (`--build-arg BASE=<parent tag>`), which keeps the Dockerfiles
// plain and buildable with a regular `docker build`.
const BaseArg = "BASE"

type Config struct {
	Config ConfigSection           `yaml:"config"`
	Images map[string]*ImageConfig `yaml:"images"`

	// Sources holds every image the program works on, one entry per file:
	// MainSource for the config file (its images section above, possibly
	// empty), plus one per --sources file.
	// Validate fills it; nothing else reads Images directly.
	Sources map[string]*ImageSource `yaml:"-"`

	// Runtime state
	IsGitRepo bool   `yaml:"-"` // Set during config load
	Path      string `yaml:"-"` // Path this config was loaded from

	changes *gitChanges // see ChangedFiles
	root    *string     // the repository root, see RepoPath
}

// gitChanges is a measured ChangedFiles result.
type gitChanges struct {
	baseRef string
	base    string
	files   []string
	err     error
}

// ChangedFiles returns the point changes are measured from (for
// Config.BaseRef) and the files changed since, relative to the repository
// root (see git ChangedSince). It is measured once: the version check and
// --changed-only of one run see the same changes.
func (c *Config) ChangedFiles() (string, []string, error) {
	if c.changes == nil || c.changes.baseRef != c.Config.BaseRef {
		base, files, err := git.NewClient(".").ChangedSince(c.Config.BaseRef)
		c.changes = &gitChanges{baseRef: c.Config.BaseRef, base: base, files: files, err: err}
	}
	return c.changes.base, c.changes.files, c.changes.err
}

// RepoPath returns p, a path relative to the working directory (or absolute),
// as git names it: relative to the repository root. Both are compared as real
// paths (symlinks resolved), so a path reached through a symlink still names
// its file. Every path compared with git's goes through it. Outside git it is
// p, cleaned.
func (c *Config) RepoPath(p string) string {
	if c.root == nil {
		root, err := git.NewClient(".").GetWorkingDirectory()
		if err == nil {
			root = realPath(root)
		}
		c.root = &root // "" outside git
	}
	if *c.root != "" {
		if abs, err := filepath.Abs(p); err == nil {
			if rel, err := filepath.Rel(*c.root, realPath(abs)); err == nil {
				return filepath.ToSlash(rel)
			}
		}
	}
	return path.Clean(filepath.ToSlash(p))
}

// realPath returns the absolute path p with its symlinks resolved, also when p
// doesn't exist (a deleted file): its longest existing part is resolved.
func realPath(p string) string {
	rest := ""
	for dir := p; ; {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// MainSource is the ID of the source holding the config file's own images.
const MainSource = "main"

// ImageSource represents a collection of images from a single file
type ImageSource struct {
	ID     string                  // Source identifier (e.g., "main", "databases")
	Path   string                  // File the images were loaded from (where their versions live)
	Images map[string]*ImageConfig // Images from this source
}

type ConfigSection struct {
	Builder       string            `yaml:"builder"`
	Workers       int               `yaml:"workers,omitempty"`
	Architectures []string          `yaml:"architectures,omitempty"` // none: the builder's own platform (no --platform)
	Dockerfiles   string            `yaml:"dockerfiles,omitempty"`   // Directory holding the Dockerfiles, relative to the config file (default: src)
	Labels        map[string]string `yaml:"labels,omitempty"`
	TaskTimeout   string            `yaml:"task_timeout,omitempty"` // Task timeout duration (e.g., "45m")
	Registry      RegistryConfig    `yaml:"registry,omitempty"`     // Push target (url + owner)

	// Command defaults
	SkipVersionCheck bool   `yaml:"skip_version_check,omitempty"` // plan/build: skip the version check
	ChangedOnly      bool   `yaml:"changed_only,omitempty"`
	BaseRef          string `yaml:"base_ref,omitempty"` // Git ref changes are measured from (default: master, then main)
	Push             bool   `yaml:"push,omitempty"`     // Push images to the registry (else keep them local)
	SBOM             bool   `yaml:"sbom,omitempty"`     // Attach an SBOM attestation to every image (docker only)

	// Version validation settings
	VersionIncrement string `yaml:"version_increment,omitempty"` // "patch" (default) or "minor"

	// Mode is the builder mode (normal, mock, mock-error): runtime state the
	// commands set from --dry-run and --with-errors after loading. Not a file
	// setting: a committed `mode: mock` would silently turn every build into
	// a dry run, so strict decoding rejects it.
	Mode string `yaml:"-"`
}

type ImageConfig struct {
	Version       string                  `yaml:"version"`
	BaseImage     string                  `yaml:"base_image,omitempty"`
	Dockerfile    string                  `yaml:"dockerfile,omitempty"`
	Architectures []string                `yaml:"architectures,omitempty"`
	Args          map[string]string       `yaml:"args,omitempty"`
	Labels        map[string]string       `yaml:"labels,omitempty"`
	Images        map[string]*ImageConfig `yaml:"images,omitempty"`

	// Internal fields populated during processing
	Key     string `yaml:"-"` // the image's own key in its `images:` map
	Name    string `yaml:"-"` // its full name: the keys from its root, joined by NameSeparator
	Parent  string `yaml:"-"` // its parent's full name ("" for a root)
	Changed bool   `yaml:"-"`
}

// isGitRepository reports whether dir is inside a git repository.
func isGitRepository(dir string) bool {
	return git.NewClient(dir).IsGitRepo()
}

// LoadConfig reads the config file at configPath, overlays the optional
// command-line overrides (a partial config map — flags win over the file),
// records where the config came from, and completes it with Validate. Pass nil
// for no overrides. Images from extra files are added with LoadAdditionalImages.
//
// Because the config is YAML-marshalable, override merging is just a YAML
// overlay: marshal the overrides map and unmarshal it onto the parsed config, so
// only the keys present are replaced. No bespoke override type or per-field code.
func LoadConfig(configPath string, overrides map[string]interface{}) (*Config, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	if err := checkRemovedSettings(configPath, data); err != nil {
		return nil, err
	}

	var config Config
	if err := decodeStrict(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config %s: %w", configPath, err)
	}

	// Overlay the override map (e.g. {"config": {"push": true}}) onto the parsed
	// config — present keys win, the rest are untouched.
	if len(overrides) > 0 {
		overlay, err := yaml.Marshal(overrides)
		if err != nil {
			return nil, fmt.Errorf("failed to encode overrides: %w", err)
		}
		if err := yaml.Unmarshal(overlay, &config); err != nil {
			return nil, fmt.Errorf("failed to apply overrides: %w", err)
		}
	}

	// Record where this config came from and whether the working directory is
	// in a git repository: every git command (changes, versions, revision
	// label) runs there, and reports paths relative to it.
	config.Path = configPath
	config.IsGitRepo = isGitRepository(".")

	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &config, nil
}

// decodeStrict decodes a YAML document into out, rejecting keys out has no
// field for: a misspelled setting (base_imge:) fails instead of being silently
// ignored. An empty document decodes to nothing.
func decodeStrict(data []byte, out any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// checkRemovedSettings rejects settings that were removed with Dockerfile
// generation, saying what replaces them: more helpful than the bare type or
// unknown-field error the strict decoding would give.
func checkRemovedSettings(file string, data []byte) error {
	var doc map[string]any
	if yaml.Unmarshal(data, &doc) != nil {
		return nil // the real parse reports it
	}
	var errs []error
	if section, ok := doc["config"].(map[string]any); ok {
		if _, ok := section["dockerfiles"].(map[string]any); ok {
			errs = append(errs, fmt.Errorf("%s: config.dockerfiles is now the Dockerfiles directory "+
				"(e.g. `dockerfiles: src`); source/destination were removed: Dockerfiles are built in place", file))
		}
		if _, ok := section["mode"]; ok {
			errs = append(errs, fmt.Errorf("%s: config.mode is not a setting: use --dry-run (and --with-errors) on plan or build", file))
		}
	}
	var walk func(prefix string, images any)
	walk = func(prefix string, images any) {
		tree, _ := images.(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(tree)) {
			name := prefix + key
			img, _ := tree[key].(map[string]any)
			if _, ok := img["envs"]; ok {
				errs = append(errs, fmt.Errorf("%s: image %q: envs was removed; set them with ENV in its Dockerfile", file, name))
			}
			walk(name+NameSeparator, img["images"])
		}
	}
	walk("", doc["images"])
	return errors.Join(errs...)
}

// Validate completes and checks a config, whether it was loaded from files or
// built in code: it applies defaults, checks values, applies the git
// constraints, registers the config's own images as the MainSource source, and
// fills in the derived fields of every source's images (name, parent, default
// Dockerfile, inherited architectures). Safe to call more than once
// (LoadAdditionalImages calls it again after adding sources).
func (c *Config) Validate() error {
	if c.Config.Builder == "" {
		c.Config.Builder = builder.BuilderDocker
	}
	if !builder.IsBuilderSupported(c.Config.Builder) {
		return fmt.Errorf("unsupported builder %q (supported: %s)", c.Config.Builder, strings.Join(builder.SupportedBuilders, ", "))
	}
	if c.Config.SBOM && c.Config.Builder != builder.BuilderDocker {
		return fmt.Errorf("sbom is only supported with the docker builder (builder: %s)", c.Config.Builder)
	}
	if c.Config.Workers == 0 {
		c.Config.Workers = 2
	}
	if c.Config.Dockerfiles == "" {
		c.Config.Dockerfiles = "src"
	}
	if c.Config.VersionIncrement == "" {
		c.Config.VersionIncrement = "patch"
	}
	if c.Config.VersionIncrement != "patch" && c.Config.VersionIncrement != "minor" {
		return fmt.Errorf("invalid version_increment: %s (must be 'patch' or 'minor')", c.Config.VersionIncrement)
	}
	if c.Config.TaskTimeout == "" {
		c.Config.TaskTimeout = DefaultTaskTimeout.String()
	}
	if d, err := time.ParseDuration(c.Config.TaskTimeout); err != nil || d <= 0 {
		return fmt.Errorf("invalid task_timeout %q: want a positive duration such as 45m or 1h", c.Config.TaskTimeout)
	}

	c.ApplyGitConstraints()

	if c.Sources == nil {
		c.Sources = make(map[string]*ImageSource)
	}
	// The config file is always a source, images or not: its global settings
	// change every image (see ChangeDetector.ImageChanges).
	c.Sources[MainSource] = &ImageSource{ID: MainSource, Path: c.Path, Images: c.Images}

	var errs []error
	// The owner is part of every image tag ("[url/]owner/name:version"); it
	// has no default, so a tag always names whose image it is.
	if c.Config.Registry.Owner == "" {
		errs = append(errs, fmt.Errorf("config.registry.owner is required: the namespace every image tag starts with (registry: {owner: myorg})"))
	}
	for _, id := range c.SourceIDs() {
		source := c.Sources[id]
		errs = append(errs, processImages(c, source.Path, nil, source.Images)...)
	}
	errs = append(errs, c.checkTags()...)
	return errors.Join(errs...)
}

// checkTags checks the tag every image is built under: a valid repository
// name, and unique across all sources (two images under one tag would
// overwrite each other).
func (c *Config) checkTags() []error {
	var errs []error
	owners := map[string]string{} // tag -> the image that builds it
	for _, id := range c.SourceIDs() {
		source := c.Sources[id]
		walkImages(source.Images, func(img *ImageConfig) {
			where := describe(source.Path, img)
			if repo := c.Config.Registry.Repository(img.Name); len(repo) > maxRepoLength {
				errs = append(errs, fmt.Errorf("%s: repository %s is longer than %d characters", where, repo, maxRepoLength))
			}
			tag := c.Config.Registry.Tag(img.Name, img.Version)
			if other, ok := owners[tag]; ok {
				errs = append(errs, fmt.Errorf("%s and %s both build %s", other, where, tag))
				return
			}
			owners[tag] = where
		})
	}
	return errs
}

// describe names an image in an error: `<file>: image "<name>"`.
func describe(file string, img *ImageConfig) string {
	if file == "" {
		return fmt.Sprintf("image %q", img.Name)
	}
	return fmt.Sprintf("%s: image %q", file, img.Name)
}

// SourceIDs returns the source IDs in a stable order: MainSource first, then
// the --sources files by name.
func (c *Config) SourceIDs() []string {
	ids := make([]string, 0, len(c.Sources))
	for id := range c.Sources {
		if id != MainSource {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if _, ok := c.Sources[MainSource]; ok {
		ids = append([]string{MainSource}, ids...)
	}
	return ids
}

// walkImages calls fn for every image in the tree, parents before children,
// siblings in name order.
func walkImages(images map[string]*ImageConfig, fn func(*ImageConfig)) {
	names := make([]string, 0, len(images))
	for name := range images {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		img := images[name]
		fn(img)
		walkImages(img.Images, fn)
	}
}

// processImages fills in the derived fields of an image tree (file is where
// it is defined, for errors) and checks every image:
//
//   - its key is valid (see checkKey); its name is its parent's name,
//     NameSeparator and its key (a root's name is its key)
//   - its version is valid (see ParseVersion)
//   - only a root sets base_image: a child is built FROM its parent
//   - its Dockerfile defaults to Dockerfile.<key>
//   - it uses its own architectures, else its parent's, else (a root) the
//     global ones; none at all means the builder's own platform (no
//     --platform). A child builds for its parent's platforms or some of them:
//     its own must be ones its parent is built for, and it can't set any when
//     its parent builds for the builder's own platform
func processImages(c *Config, file string, parent *ImageConfig, images map[string]*ImageConfig) []error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(images)) {
		img := images[key]
		if img == nil { // `name:` with nothing under it
			img = &ImageConfig{}
			images[key] = img
		}
		img.Key, img.Name, img.Parent = key, key, ""
		if parent != nil {
			img.Name, img.Parent = parent.Name+NameSeparator+key, parent.Name
		}
		where := describe(file, img)

		if err := checkKey(key); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		if _, err := ParseVersion(img.Version); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		if parent != nil && img.BaseImage != "" {
			errs = append(errs, fmt.Errorf("%s: base_image is only for root images; a child is built FROM its parent %q", where, parent.Name))
		}
		if img.Dockerfile == "" {
			img.Dockerfile = "Dockerfile." + key
		}

		switch {
		case len(img.Architectures) == 0 && parent != nil:
			img.Architectures = parent.Architectures
		case len(img.Architectures) == 0:
			img.Architectures = c.Config.Architectures
		case parent != nil && len(parent.Architectures) == 0:
			errs = append(errs, fmt.Errorf("%s: architectures %s set, but its parent %q has none (it builds for the builder's own platform): "+
				"a child builds for its parent's platforms, so set them on the parent (or globally)",
				where, strings.Join(img.Architectures, ", "), parent.Name))
		case parent != nil:
			for _, arch := range img.Architectures {
				if !slices.Contains(parent.Architectures, arch) {
					errs = append(errs, fmt.Errorf("%s: architecture %s is not one its parent %q is built for (%s)",
						where, arch, parent.Name, strings.Join(parent.Architectures, ", ")))
				}
			}
		}

		errs = append(errs, processImages(c, file, img, img.Images)...)
	}
	return errs
}

// ApplyGitConstraints disables features that require a git repository when none
// is available: version validation and changed-only. It is idempotent and warns
// only when it actually changes a setting, so it is safe to re-run.
func (c *Config) ApplyGitConstraints() {
	if c.IsGitRepo || (c.Config.SkipVersionCheck && !c.Config.ChangedOnly) {
		return
	}
	reason := "not in a git repository"
	if exec.Command("git", "--version").Run() != nil {
		reason = "git is not installed or not in PATH"
	}
	if !c.Config.SkipVersionCheck {
		log.Warn().Msgf("%s: enabling skip-version-check (version validation requires git)", reason)
		c.Config.SkipVersionCheck = true
	}
	if c.Config.ChangedOnly {
		log.Warn().Msgf("%s: disabling changed-only (requires git to detect changes)", reason)
		c.Config.ChangedOnly = false
	}
}

// LoadAdditionalImages loads additional image definitions from glob patterns,
// one source per file, then re-runs Validate. A source is named after its file
// ("databases.yaml" → "databases"); the config file itself is skipped, and so
// are files without images. Every pattern must match a file, and two files may
// not give the same source name (nor MainSource's): their images would replace
// each other.
func (c *Config) LoadAdditionalImages(configPath string, patterns []string) error {
	absConfigPath, err := filepath.Abs(configPath)
	if err != nil {
		absConfigPath = configPath
	}
	if c.Sources == nil {
		c.Sources = make(map[string]*ImageSource)
	}
	loaded := map[string]string{} // abs path -> source ID, files matched by several patterns load once

	for _, pattern := range patterns {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return fmt.Errorf("invalid glob pattern %s: %w", pattern, err)
		}
		if len(matches) == 0 {
			return fmt.Errorf("--sources pattern %q matches no file", pattern)
		}

		for _, file := range matches {
			absFile, err := filepath.Abs(file)
			if err != nil {
				absFile = file
			}
			if absFile == absConfigPath || loaded[absFile] != "" {
				continue
			}

			sourceID := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
			if sourceID == MainSource {
				return fmt.Errorf("--sources file %s: the name %q is reserved for the config file's own images; rename the file", file, MainSource)
			}
			if other, ok := c.Sources[sourceID]; ok {
				return fmt.Errorf("--sources files %s and %s have the same name %q: rename one", other.Path, file, sourceID)
			}

			data, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("failed to read image file %s: %w", file, err)
			}
			if err := checkRemovedSettings(file, data); err != nil {
				return err
			}
			// A --sources file holds images only.
			var imageFile struct {
				Images map[string]*ImageConfig `yaml:"images"`
			}
			if err := decodeStrict(data, &imageFile); err != nil {
				return fmt.Errorf("failed to parse image file %s (it may only have an images section): %w", file, err)
			}
			loaded[absFile] = sourceID
			if len(imageFile.Images) == 0 {
				continue
			}
			c.Sources[sourceID] = &ImageSource{ID: sourceID, Path: file, Images: imageFile.Images}
		}
	}

	// Complete the new sources' images.
	return c.Validate()
}

// GetTaskTimeout returns the task timeout (Validate rejects invalid ones and
// sets the default).
func (c *Config) GetTaskTimeout() time.Duration {
	if d, err := time.ParseDuration(c.Config.TaskTimeout); err == nil && d > 0 {
		return d
	}
	return DefaultTaskTimeout
}

// DockerfilesDir returns the directory holding the Dockerfiles: the
// dockerfiles setting, resolved relative to the config file's folder (so a
// config works from any working directory). Every path arbor reports or builds
// with starts from it, relative to the working directory unless the config
// path or the setting is absolute.
func (c *Config) DockerfilesDir() string {
	if filepath.IsAbs(c.Config.Dockerfiles) {
		return filepath.Clean(c.Config.Dockerfiles)
	}
	return filepath.Join(filepath.Dir(c.Path), c.Config.Dockerfiles)
}

// GetDockerfilePath returns the image's Dockerfile path inside dir (the
// config's DockerfilesDir). One Dockerfile per image; architecture is a
// build-time flag, not a file variant.
func (img *ImageConfig) GetDockerfilePath(dir string) string {
	return filepath.Join(dir, img.Dockerfile)
}

// GetBuildContext returns the image's build context: the directory its
// Dockerfile is in (the dockerfiles directory, or a subfolder of it when
// `dockerfile:` names one, e.g. api/Dockerfile). COPY/ADD paths are relative to
// it, so the Dockerfile builds the same with or without arbor.
func (img *ImageConfig) GetBuildContext(dir string) string {
	return filepath.Dir(img.GetDockerfilePath(dir))
}
