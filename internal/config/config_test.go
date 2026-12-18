package config_test

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/test/examples"
)

// Loading an example keeps the file's settings and completes every image:
// name, parent, default Dockerfile and inherited architectures.
func TestLoad_Example(t *testing.T) {
	cfg := examples.Load(t, examples.Hierarchy)

	if cfg.Config.Workers != 4 || cfg.Config.Registry.Owner != "acme" ||
		cfg.Config.Dockerfiles != "src" || cfg.Config.Labels["project"] != "hierarchy-example" {
		t.Errorf("file settings not kept: %+v", cfg.Config)
	}
	// dockerfiles is relative to the config file (examples/hierarchy/config.yaml).
	if got := cfg.DockerfilesDir(); got != "examples/hierarchy/src" {
		t.Errorf("DockerfilesDir() = %q, want examples/hierarchy/src", got)
	}
	if ids := cfg.SourceIDs(); len(ids) != 1 || ids[0] != config.MainSource {
		t.Fatalf("sources = %v, want [main]", ids)
	}
	frontend := cfg.Sources[config.MainSource].Images["ubuntu"].Images["nodejs"].Images["frontend"]
	checks := []struct{ what, got, want string }{
		{"key", frontend.Key, "frontend"},
		{"name", frontend.Name, "ubuntu_nodejs_frontend"},
		{"parent", frontend.Parent, "ubuntu_nodejs"},
		{"dockerfile", frontend.GetDockerfilePath(cfg.DockerfilesDir()), "examples/hierarchy/src/frontend/Dockerfile"},
		{"architectures", strings.Join(frontend.Architectures, ","), "linux/amd64"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("frontend %s = %q, want %q", c.what, c.got, c.want)
		}
	}
}

// The Dockerfile is Dockerfile.<name> in the dockerfiles directory unless the
// image's dockerfile setting names another (a shared file, or one in a
// subfolder); the build context is the Dockerfile's folder.
func TestLoad_DockerfileAndContext(t *testing.T) {
	cfg := examples.Load(t, examples.Hierarchy)
	ubuntu := cfg.Sources[config.MainSource].Images["ubuntu"]
	for _, tt := range []struct {
		img                 *config.ImageConfig
		dockerfile, context string
	}{
		{ubuntu, "examples/hierarchy/src/Dockerfile.ubuntu", "examples/hierarchy/src"},                    // default
		{ubuntu.Images["nodejs22"], "examples/hierarchy/src/Dockerfile.nodejs", "examples/hierarchy/src"}, // shared
		{ubuntu.Images["api"], "examples/hierarchy/src/api/Dockerfile", "examples/hierarchy/src/api"},     // subfolder
	} {
		if got := tt.img.GetDockerfilePath(cfg.DockerfilesDir()); got != tt.dockerfile {
			t.Errorf("%s dockerfile = %q, want %q", tt.img.Name, got, tt.dockerfile)
		}
		if got := tt.img.GetBuildContext(cfg.DockerfilesDir()); got != tt.context {
			t.Errorf("%s build context = %q, want %q", tt.img.Name, got, tt.context)
		}
	}
}

// Overrides (what the commands build from their flags) are overlaid on the
// file: present keys win, the others keep the file's values.
func TestLoadConfig_Overrides(t *testing.T) {
	path := examples.Config(examples.MultiArch) // push: true, builder: docker
	cfg, err := config.LoadConfig(path, map[string]any{
		"config": map[string]any{"push": false, "task_timeout": "1h"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Config.Push || cfg.Config.TaskTimeout != "1h" {
		t.Errorf("overrides not applied: push=%v task_timeout=%q", cfg.Config.Push, cfg.Config.TaskTimeout)
	}
	if cfg.Config.Builder != "docker" || len(cfg.Config.Architectures) != 2 {
		t.Errorf("file values lost: builder=%q architectures=%v", cfg.Config.Builder, cfg.Config.Architectures)
	}

	cfg, err = config.LoadConfig(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Config.Push {
		t.Error("without overrides push should keep the file's true")
	}
}

func TestLoadConfig_Errors(t *testing.T) {
	examples.Write(t, map[string]string{
		"malformed.yaml":  "config:\n  builder: docker\n  invalid: [\n",
		"increment.yaml":  "config:\n  version_increment: major\nimages:\n  app:\n    version: 1.0.0\n",
		"mode.yaml":       "config:\n  mode: mock\n  registry:\n    owner: test\n",
		"unreadable.yaml": "images: {}\n",
	})
	if err := os.Chmod("unreadable.yaml", 0); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ file, wantErr string }{
		{"missing.yaml", "failed to read config file"},
		{"unreadable.yaml", "failed to read config file"},
		{"malformed.yaml", "failed to parse config"},
		{"increment.yaml", "invalid version_increment: major (must be 'patch' or 'minor')"},
		// The builder mode comes from --dry-run, never from the file.
		{"mode.yaml", "config.mode is not a setting: use --dry-run"},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			if tt.file == "unreadable.yaml" && os.Geteuid() == 0 {
				t.Skip("root reads files regardless of their permissions")
			}
			if _, err := config.LoadConfig(tt.file, nil); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("LoadConfig(%s) = %v, want an error containing %q", tt.file, err, tt.wantErr)
			}
		})
	}
}

// An empty file is not a config: the owner is required. With it, a config
// without images is valid and has nothing to build; it is still the main
// source (its settings apply to every --sources image).
func TestLoadConfig_Empty(t *testing.T) {
	examples.Write(t, map[string]string{"config.yaml": ""})
	if _, err := config.LoadConfig("config.yaml", nil); err == nil || !strings.Contains(err.Error(), "config.registry.owner is required") {
		t.Errorf("empty file: error = %v, want the owner requirement", err)
	}
	cfg := examples.Files(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\n"})
	if ids := cfg.SourceIDs(); !slices.Equal(ids, []string{config.MainSource}) || len(cfg.Sources[config.MainSource].Images) != 0 {
		t.Errorf("sources = %v, want only an empty %s", ids, config.MainSource)
	}
}

// The builder check run by build: mock modes (--dry-run) never probe a real
// daemon. An unsupported builder (kaniko was removed) fails at load.
func TestValidateBuilder(t *testing.T) {
	for _, mode := range []builder.BuilderMode{builder.ModeMock, builder.ModeMockError} {
		cfg := examples.Load(t, examples.Minimal)
		cfg.Config.Mode = string(mode)
		if err := cfg.ValidateBuilder(); err != nil {
			t.Errorf("mode %s: ValidateBuilder() = %v, want nil", mode, err)
		}
	}

	for _, name := range []string{"nonexistent", "kaniko"} {
		examples.Write(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\n  builder: " + name + "\n"})
		_, err := config.LoadConfig("config.yaml", nil)
		if err == nil || !strings.Contains(err.Error(), "unsupported builder") {
			t.Errorf("builder %s: LoadConfig() error = %v, want unsupported builder", name, err)
		}
	}
}

// SBOM attestations only exist with docker: sbom with podman or buildah fails at
// load; with docker (the multiarch example sets it) it loads.
func TestValidateSBOM(t *testing.T) {
	cfg := examples.Load(t, examples.MultiArch)
	if !cfg.Config.SBOM {
		t.Error("multiarch example: sbom = false, want true")
	}
	for _, name := range []string{builder.BuilderPodman, builder.BuilderBuildah} {
		examples.Write(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\n  builder: " + name + "\n  sbom: true\n"})
		_, err := config.LoadConfig("config.yaml", nil)
		if err == nil || !strings.Contains(err.Error(), "sbom is only supported with the docker builder") {
			t.Errorf("builder %s: LoadConfig() error = %v, want sbom docker-only", name, err)
		}
	}
}

// task_timeout defaults to 30m (multi-arch builds under emulation are slow); a
// configured value is used as is.
func TestTaskTimeout(t *testing.T) {
	cfg := examples.Files(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\nimages: {}\n"})
	if got := cfg.GetTaskTimeout(); got != 30*time.Minute {
		t.Errorf("default task timeout = %s, want 30m", got)
	}
	cfg = examples.Files(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\n  task_timeout: 45m\nimages: {}\n"})
	if got := cfg.GetTaskTimeout(); got != 45*time.Minute {
		t.Errorf("task timeout = %s, want 45m", got)
	}
}

// Without architectures anywhere, no image has any: each is built for the
// builder's own platform (no --platform, see the plan tests), and children
// follow their parent.
func TestNoArchitectures(t *testing.T) {
	cfg := examples.Files(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\n" +
		"images:\n  base:\n    version: 1.0.0\n    images:\n      app:\n        version: 1.0.0\n"})
	base := cfg.Sources[config.MainSource].Images["base"]
	if len(cfg.Config.Architectures) != 0 || len(base.Architectures) != 0 || len(base.Images["app"].Architectures) != 0 {
		t.Errorf("architectures = global %v, base %v, app %v; want none", cfg.Config.Architectures, base.Architectures, base.Images["app"].Architectures)
	}
}
