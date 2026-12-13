package config_test

import (
	"strings"
	"testing"

	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/test/examples"
)

// Unknown keys fail the load: a misspelled setting would otherwise be
// silently ignored.
func TestLoad_UnknownKeys(t *testing.T) {
	for _, tt := range []struct {
		name, config, want string
	}{
		{"image field", "images:\n  app:\n    version: 1.0.0\n    base_imge: alpine:3.20\n", "field base_imge not found"},
		{"config setting", "config:\n  archs: [linux/amd64]\nimages: {}\n", "field archs not found"},
		{"top-level key", "image:\n  app:\n    version: 1.0.0\n", "field image not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := loadErr(t, tt.config)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "failed to parse config config.yaml") {
				t.Errorf("load error = %v, want a parse error containing %q", err, tt.want)
			}
		})
	}
}

// loadSources loads config.yaml plus the --sources patterns from files.
func loadSources(t *testing.T, files map[string]string, patterns ...string) (*config.Config, error) {
	t.Helper()
	if _, ok := files["config.yaml"]; !ok {
		files["config.yaml"] = "config:\n  registry:\n    owner: test\nimages:\n  base:\n    version: 1.0.0\n"
	}
	examples.Write(t, files)
	cfg, err := config.LoadConfig("config.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, cfg.LoadAdditionalImages("config.yaml", patterns)
}

// A --sources file holds images only, named after the file; names must not
// clash, and every pattern must match something.
func TestLoadAdditionalImages_Rules(t *testing.T) {
	for _, tt := range []struct {
		name     string
		files    map[string]string
		patterns []string
		want     string
	}{
		{"settings in a sources file",
			map[string]string{"web.yaml": "config:\n  push: true\nimages:\n  web:\n    version: 1.0.0\n"},
			[]string{"web.yaml"}, "failed to parse image file web.yaml (it may only have an images section)"},
		{"reserved name",
			map[string]string{"stacks/main.yaml": "images:\n  web:\n    version: 1.0.0\n"},
			[]string{"stacks/*.yaml"}, `--sources file stacks/main.yaml: the name "main" is reserved`},
		{"same name in two folders",
			map[string]string{"a/web.yaml": "images:\n  web:\n    version: 1.0.0\n", "b/web.yaml": "images:\n  site:\n    version: 1.0.0\n"},
			[]string{"a/*.yaml", "b/*.yaml"}, `--sources files a/web.yaml and b/web.yaml have the same name "web"`},
		{"pattern without matches",
			map[string]string{"web.yaml": "images:\n  web:\n    version: 1.0.0\n"},
			[]string{"web.yaml", "stack/*.yaml"}, `--sources pattern "stack/*.yaml" matches no file`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := loadSources(t, tt.files, tt.patterns...); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

// A file matched by several patterns is loaded once, and the config file
// matched by a pattern (`--sources "*.yaml"`) is skipped.
func TestLoadAdditionalImages_FileMatchedTwice(t *testing.T) {
	cfg, err := loadSources(t, map[string]string{"web.yaml": "images:\n  web:\n    version: 1.0.0\n"},
		"*.yaml", "web.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if ids := cfg.SourceIDs(); len(ids) != 2 || ids[0] != config.MainSource || ids[1] != "web" {
		t.Errorf("sources = %v, want [main web]", ids)
	}
}
