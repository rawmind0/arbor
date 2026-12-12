package plan

import (
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/test/examples"
	"github.com/rawmind0/arbor/test/testutil"
)

func TestBuildPlan_Validate(t *testing.T) {
	tests := []struct {
		name      string
		useCase   string
		setupPlan func(*BuildPlan) // optional mutation to force an edge case
		wantErr   bool
	}{
		{name: "valid plan with single image", useCase: examples.Minimal},
		{name: "valid plan with hierarchy", useCase: examples.Hierarchy},
		{
			name:      "empty plan forces error",
			useCase:   examples.Minimal,
			wantErr:   true,
			setupPlan: func(p *BuildPlan) { p.Queues = []Queue{} },
		},
		{
			name:    "plan with empty queue",
			useCase: examples.Minimal,
			wantErr: true,
			setupPlan: func(p *BuildPlan) {
				if len(p.Queues) > 0 {
					p.Queues[0].Commands = []BuildCommand{}
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := planFromExample(t, tt.useCase, builder.ModeMock)
			if tt.setupPlan != nil {
				tt.setupPlan(plan)
			}
			if err := plan.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestBuildPlan_HelperMethods(t *testing.T) {
	// hierarchy = ubuntu, tools, nodejs, nodejs22, golang, api, frontend, backend, worker
	plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

	t.Run("GetTotalCommands", func(t *testing.T) {
		if total := plan.GetTotalCommands(); total != 9 {
			t.Errorf("GetTotalCommands() = %d, want 9", total)
		}
	})

	t.Run("GetTotalBatches", func(t *testing.T) {
		if total := plan.GetTotalBatches(); total < 1 {
			t.Errorf("GetTotalBatches() = %d, want at least 1", total)
		}
	})
}

func TestLoadFromFile(t *testing.T) {
	plan := planFromExample(t, examples.Minimal, builder.ModeMock)

	planFile := filepath.Join(t.TempDir(), "test.yaml")
	data, err := yaml.Marshal(plan)
	if err != nil {
		t.Fatalf("Failed to marshal plan: %v", err)
	}
	testutil.WriteFile(t, planFile, string(data))

	loaded, err := LoadFromFile(planFile)
	if err != nil {
		t.Fatalf("Failed to load plan: %v", err)
	}
	if loaded.Metadata.Version != plan.Metadata.Version {
		t.Errorf("Version mismatch: got %s, want %s", loaded.Metadata.Version, plan.Metadata.Version)
	}
	if len(loaded.Queues) != len(plan.Queues) {
		t.Errorf("Queue count mismatch: got %d, want %d", len(loaded.Queues), len(plan.Queues))
	}
	if loaded.GetTotalCommands() != plan.GetTotalCommands() {
		t.Errorf("Command count mismatch: got %d, want %d", loaded.GetTotalCommands(), plan.GetTotalCommands())
	}
}

func TestPlanEdgeCases(t *testing.T) {
	t.Run("LoadFromFile with non-existent file", func(t *testing.T) {
		if _, err := LoadFromFile("/non/existent/file.yaml"); err == nil {
			t.Error("Expected error for non-existent file")
		}
	})

	t.Run("LoadFromFile with invalid YAML", func(t *testing.T) {
		badFile := filepath.Join(t.TempDir(), "bad.yaml")
		testutil.WriteFile(t, badFile, "not: valid: yaml: structure:")
		if _, err := LoadFromFile(badFile); err == nil {
			t.Error("Expected error for invalid YAML")
		}
	})

	t.Run("multi-arch does not multiply commands", func(t *testing.T) {
		// The multiarch use case is ubuntu -> {golang -> app, agent -> agent-app}
		// (5 images), mostly built for two architectures. Architecture is a
		// build flag, so each image is still exactly one command.
		plan := planFromExample(t, examples.MultiArch, builder.ModeMock)
		if plan.GetTotalCommands() != 5 {
			t.Errorf("Expected 5 commands (one per image), got %d", plan.GetTotalCommands())
		}
		if len(plan.Queues) != 1 {
			t.Errorf("Expected 1 queue (one per source), got %d", len(plan.Queues))
		}
	})
}

func TestBuildPlan_SaveToFileRoundTrip(t *testing.T) {
	// A plan produced by the real generator in mock mode (commands come from the
	// pipeline, not hand-written).
	plan := planFromExample(t, examples.Minimal, builder.ModeMock)

	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "plan."+format)

			if err := plan.SaveToFile(path, format); err != nil {
				t.Fatalf("SaveToFile(%s) failed: %v", format, err)
			}

			loaded, err := LoadFromFile(path)
			if err != nil {
				t.Fatalf("LoadFromFile failed: %v", err)
			}
			if loaded.Metadata.Version != plan.Metadata.Version {
				t.Errorf("Version mismatch: got %s, want %s", loaded.Metadata.Version, plan.Metadata.Version)
			}
			if loaded.GetTotalCommands() != plan.GetTotalCommands() {
				t.Errorf("Command count mismatch: got %d, want %d", loaded.GetTotalCommands(), plan.GetTotalCommands())
			}
		})
	}
}

// Without push, docker loads images locally, and only the containerd image
// store holds several platforms of one image or an SBOM attestation: the plan
// says when it needs that store.
func TestLocalLoadNeed(t *testing.T) {
	tests := []struct {
		name    string
		example string
		push    bool
		sbom    bool
		want    string
	}{
		{"single-arch loaded", examples.Minimal, false, false, ""},
		{"multi-arch pushed", examples.MultiArch, true, false, ""},
		{"sbom pushed", examples.MultiArch, true, true, ""},
		{"multi-arch loaded", examples.MultiArch, false, false, "loading multi-platform image registry.example.com/myorg/"},
		{"sbom loaded", examples.Minimal, false, true, "loading SBOM attestations"},
		{"podman loads its own lists", examples.Podman, false, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := examples.Load(t, tt.example)
			cfg.Config.Push, cfg.Config.SBOM = tt.push, tt.sbom
			p, err := NewGenerator(cfg).Generate()
			if err != nil {
				t.Fatal(err)
			}
			got := p.LocalLoadNeed()
			if (tt.want == "") != (got == "") || !strings.HasPrefix(got, tt.want) {
				t.Errorf("LocalLoadNeed() = %q, want %q", got, tt.want)
			}
		})
	}
}

// A saved plan is loaded only in the current format: an older plan has no
// depends_on, so running it would ignore the build order.
func TestLoadFromFile_FormatVersion(t *testing.T) {
	plan := planFromExample(t, examples.Minimal, builder.ModeMock)
	if plan.Metadata.Version != FormatVersion {
		t.Fatalf("generated plan version = %q, want %q", plan.Metadata.Version, FormatVersion)
	}
	plan.Metadata.Version = "1.0.0"
	for _, format := range []string{"json", "yaml"} {
		path := filepath.Join(t.TempDir(), "old."+format)
		if err := plan.SaveToFile(path, format); err != nil {
			t.Fatal(err)
		}
		_, err := LoadFromFile(path)
		if err == nil || !strings.Contains(err.Error(), `format version "1.0.0", this arbor reads "`+FormatVersion+`"`) {
			t.Errorf("%s: expected a format version error, got %v", format, err)
		}
	}
}
