package plan

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/test/examples"
)

func TestNewFormatter(t *testing.T) {
	plan := &BuildPlan{}
	var buf bytes.Buffer

	formatter := NewFormatter(plan, &buf)
	if formatter == nil {
		t.Fatal("NewFormatter returned nil")
	}
	if formatter.plan != plan {
		t.Error("Formatter plan mismatch")
	}
	if formatter.writer != &buf {
		t.Error("Formatter writer mismatch")
	}
}

func TestFormatter_Format(t *testing.T) {
	// Use hierarchical scenario for comprehensive testing
	plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

	tests := []struct {
		name        string
		format      string
		wantErr     bool
		checkOutput func(t *testing.T, output string)
	}{
		{
			name:    "human format",
			format:  "human",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				// Check for key sections
				if !strings.Contains(output, "BUILD PLAN") {
					t.Error("Missing BUILD PLAN header")
				}
				if !strings.Contains(output, "METADATA") {
					t.Error("Missing METADATA section")
				}
				if !strings.Contains(output, "EXECUTION QUEUES") {
					t.Error("Missing EXECUTION QUEUES section")
				}
				if !strings.Contains(output, "BUILD COMMANDS") {
					t.Error("Missing BUILD COMMANDS section")
				}
			},
		},
		{
			name:    "text format (alias for human)",
			format:  "text",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				if !strings.Contains(output, "BUILD PLAN") {
					t.Error("Missing BUILD PLAN header")
				}
			},
		},
		{
			name:    "json format",
			format:  "json",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				var p BuildPlan
				if err := json.Unmarshal([]byte(output), &p); err != nil {
					t.Errorf("Invalid JSON output: %v", err)
				}
				if len(p.Queues) == 0 {
					t.Error("No queues in JSON output")
				}
			},
		},
		{
			name:    "yaml format",
			format:  "yaml",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				var p BuildPlan
				if err := yaml.Unmarshal([]byte(output), &p); err != nil {
					t.Errorf("Invalid YAML output: %v", err)
				}
				if len(p.Queues) == 0 {
					t.Error("No queues in YAML output")
				}
			},
		},
		{
			name:    "yml format (alias for yaml)",
			format:  "yml",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				var p BuildPlan
				if err := yaml.Unmarshal([]byte(output), &p); err != nil {
					t.Errorf("Invalid YAML output: %v", err)
				}
			},
		},
		{
			name:    "commands format",
			format:  "commands",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				if !strings.Contains(output, "#!/bin/bash") {
					t.Error("Missing shebang")
				}
				if !strings.Contains(output, "docker build") && !strings.Contains(output, "podman build") {
					t.Error("Missing build commands")
				}
				if !strings.Contains(output, "# Level 1") {
					t.Error("Missing level markers")
				}
			},
		},
		{
			name:    "graph format",
			format:  "graph",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				if !strings.Contains(output, "digraph BuildPlan") {
					t.Error("Missing DOT graph header")
				}
				if !strings.Contains(output, "subgraph") {
					t.Error("Missing subgraph clusters")
				}
			},
		},
		{
			name:    "invalid format",
			format:  "invalid",
			wantErr: true,
		},
		{
			name:    "empty format (defaults to human)",
			format:  "",
			wantErr: false,
			checkOutput: func(t *testing.T, output string) {
				if !strings.Contains(output, "BUILD PLAN") {
					t.Error("Default format should be human")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			formatter := NewFormatter(plan, &buf)

			err := formatter.Format(tt.format)
			if (err != nil) != tt.wantErr {
				t.Errorf("Format() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr && tt.checkOutput != nil {
				tt.checkOutput(t, buf.String())
			}
		})
	}
}

func TestFormatter_formatHuman(t *testing.T) {
	// Use the hierarchy scenario for comprehensive human format testing
	plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

	// Enrich plan with additional metadata for testing
	plan.Metadata.Generated = time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)
	plan.Metadata.ChangedOnly = true
	plan.Metadata.TaskTimeout = 5 * time.Minute
	plan.Metadata.GitInfo = &GitInfo{
		Branch:  "main",
		IsClean: false,
	}

	var buf bytes.Buffer
	formatter := NewFormatter(plan, &buf)

	if err := formatter.formatHuman(); err != nil {
		t.Fatalf("formatHuman() failed: %v", err)
	}

	output := buf.String()

	// Check all expected sections
	expectedStrings := []string{
		"BUILD PLAN",
		"METADATA",
		"Version:",
		"Generated:",
		"Config:",
		"Builder:",
		"Workers:",
		"Total Images:",
		"Git Info:",
		"Branch:",
		"Clean:",
		"EXECUTION QUEUES",
		"Queue: main",
		"Batch",
		"BUILD COMMANDS",
		"Image:",
		"Arch:",
		"Dockerfile:",
		// Labels might not be shown if there are more than 3
	}

	for _, expected := range expectedStrings {
		if !strings.Contains(output, expected) {
			t.Errorf("Missing expected content: %s", expected)
		}
	}
}

func TestFormatter_formatCommands(t *testing.T) {
	// Use the multisource scenario which has multiple images
	plan := planFromExample(t, examples.MultiSource, builder.ModeMock)

	// Override builder to podman for testing variety
	plan.Metadata.Builder = "podman"

	var buf bytes.Buffer
	formatter := NewFormatter(plan, &buf)

	if err := formatter.formatCommands(); err != nil {
		t.Fatalf("formatCommands() failed: %v", err)
	}

	output := buf.String()
	lines := strings.Split(output, "\n")

	// Check structure
	if !strings.HasPrefix(lines[0], "#!/bin/bash") {
		t.Error("Missing shebang")
	}

	if !strings.Contains(output, "# Level 1") || !strings.Contains(output, "# Level 2") {
		t.Error("Missing level markers")
	}
	// The script runs the images one after another and stops at the first
	// failure: a `wait` would be a no-op, since nothing runs in the background.
	if !strings.Contains(output, "\nset -e\n") {
		t.Error("Missing set -e")
	}
	if strings.Contains(output, "\nwait\n") {
		t.Error("Unexpected wait: no command runs in the background")
	}

	// Should have build commands
	if !strings.Contains(output, "build") {
		t.Error("Missing build commands")
	}
}

func TestFormatter_formatGraph(t *testing.T) {
	// Use hierarchical scenario for clear dependency visualization
	plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

	var buf bytes.Buffer
	formatter := NewFormatter(plan, &buf)

	if err := formatter.formatGraph(); err != nil {
		t.Fatalf("formatGraph() failed: %v", err)
	}

	output := buf.String()

	// Check DOT format structure
	if !strings.Contains(output, "digraph BuildPlan") {
		t.Error("Missing DOT graph header")
	}

	// Check for nodes - the hierarchy is ubuntu -> {nodejs, golang} -> {frontend, backend, worker}
	// Each child points to the image it is built FROM.
	for _, edge := range []string{
		`"acme/ubuntu_nodejs:20.0.2" -> "acme/ubuntu:22.04.2";`,
		`"acme/ubuntu_nodejs_frontend:1.0.2" -> "acme/ubuntu_nodejs:20.0.2";`,
	} {
		if !strings.Contains(output, edge) {
			t.Errorf("Missing dependency edge %s", edge)
		}
	}
	if strings.Contains(output, `"acme/ubuntu:22.04.2" ->`) {
		t.Error("A root has no parent edge")
	}
	expectedImages := []string{"ubuntu", "nodejs", "frontend"}
	for _, img := range expectedImages {
		if !strings.Contains(output, img) {
			t.Errorf("Missing expected image in graph: %s", img)
		}
	}
}

func TestFormatter_WithAllScenarios(t *testing.T) {
	scenarios := []string{
		examples.Minimal,
		examples.Hierarchy,
		examples.MultiArch,
		examples.MultiSource,
	}

	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			// Generate plan from the example use case
			plan := planFromExample(t, scenario, builder.ModeMock)

			// Test all formats with each scenario
			formats := []string{"human", "json", "yaml", "commands", "graph"}
			for _, format := range formats {
				t.Run(format, func(t *testing.T) {
					var buf bytes.Buffer
					formatter := NewFormatter(plan, &buf)

					if err := formatter.Format(format); err != nil {
						t.Errorf("Format(%s) failed for scenario %s: %v", format, scenario, err)
					}

					if buf.Len() == 0 {
						t.Errorf("Format(%s) produced no output for scenario %s", format, scenario)
					}
				})
			}
		})
	}
}

func TestFormatter_EdgeCases(t *testing.T) {
	t.Run("empty plan", func(t *testing.T) {
		// Generate a plan and clear its queues to create empty plan
		plan := planFromExample(t, examples.Minimal, builder.ModeMock)
		plan.Queues = []Queue{}
		plan.Metadata.TotalImages = 0

		var buf bytes.Buffer
		formatter := NewFormatter(plan, &buf)

		// Should handle empty plan gracefully
		err := formatter.Format("human")
		if err != nil {
			t.Errorf("Format should handle empty plan: %v", err)
		}
	})

	t.Run("plan with minimal data", func(t *testing.T) {
		// Use the minimal scenario
		plan := planFromExample(t, examples.Minimal, builder.ModeMock)

		// Simplify to single command for minimal test
		if len(plan.Queues) > 0 && len(plan.Queues[0].Commands) > 0 {
			firstCmd := plan.Queues[0].Commands[0]
			plan.Queues = []Queue{
				{
					ID:       "main",
					Batches:  []Batch{{Tasks: []string{firstCmd.ImageTag}}},
					Commands: []BuildCommand{firstCmd},
				},
			}
			plan.Metadata.TotalImages = 1
		}

		formats := []string{"human", "json", "yaml", "commands", "graph"}
		for _, format := range formats {
			var buf bytes.Buffer
			formatter := NewFormatter(plan, &buf)

			if err := formatter.Format(format); err != nil {
				t.Errorf("Format(%s) failed for minimal plan: %v", format, err)
			}
		}
	})
}

// The commands script runs every step of every image (podman: drop the old
// local list, a failure of which is fine, build, push) and quotes what the
// shell would split: the login's `sh -c` script.
func TestFormatter_CommandsRunEveryStep(t *testing.T) {
	plan := planFromExample(t, examples.Podman, builder.ModeNormal)
	for _, format := range []string{"commands", "human"} {
		var buf bytes.Buffer
		if err := NewFormatter(plan, &buf).Format(format); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		for _, want := range []string{
			`printf "%s" "$REGISTRY_PASSWORD" | podman login -u "$REGISTRY_USERNAME" --password-stdin registry.example.com'`,
			`sh -c 'if [ -z "${REGISTRY_USERNAME:-}" ]; then`,
			`podman manifest rm registry.example.com/myorg/alpine:3.21.0 >/dev/null 2>&1 || true`,
			"podman build --platform linux/amd64,linux/arm64 --manifest registry.example.com/myorg/alpine:3.21.0 --jobs 2 ",
			"podman manifest push --all registry.example.com/myorg/alpine_python_app:v1.1.0 docker://registry.example.com/myorg/alpine_python_app:v1.1.0",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s output misses %q:\n%s", format, want, out)
			}
		}
	}
}
