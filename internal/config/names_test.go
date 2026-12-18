package config_test

import (
	"strings"
	"testing"

	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/test/examples"
)

// loadErr loads config.yaml with the given content and returns the load error.
func loadErr(t *testing.T, content string) error {
	t.Helper()
	examples.Write(t, map[string]string{"config.yaml": content})
	_, err := config.LoadConfig("config.yaml", nil)
	return err
}

// An image's name is its place in the hierarchy: its parent's name, "_" and
// its own key. Keys can't contain "_", so a name maps back to one image.
func TestNames_ComposedFromTheHierarchy(t *testing.T) {
	cfg := examples.Files(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\nimages:\n" +
			"  ubuntu:\n    version: 1.0.0\n    images:\n" +
			"      golang:\n        version: 1.0.0\n        images:\n" +
			"          api:\n            version: 1.0.0\n" +
			"          golang-api:\n            version: 1.0.0\n" +
			"  alpine:\n    version: 1.0.0\n    images:\n" +
			"      golang:\n        version: 2.0.0\n",
	})
	ubuntu := cfg.Sources[config.MainSource].Images["ubuntu"]
	for _, tt := range []struct {
		img                      *config.ImageConfig
		key, name, parent, dfile string
	}{
		{ubuntu, "ubuntu", "ubuntu", "", "Dockerfile.ubuntu"},
		{ubuntu.Images["golang"], "golang", "ubuntu_golang", "ubuntu", "Dockerfile.golang"},
		{ubuntu.Images["golang"].Images["api"], "api", "ubuntu_golang_api", "ubuntu_golang", "Dockerfile.api"},
		{ubuntu.Images["golang"].Images["golang-api"], "golang-api", "ubuntu_golang_golang-api", "ubuntu_golang", "Dockerfile.golang-api"},
		{cfg.Sources[config.MainSource].Images["alpine"].Images["golang"], "golang", "alpine_golang", "alpine", "Dockerfile.golang"},
	} {
		if tt.img.Key != tt.key || tt.img.Name != tt.name || tt.img.Parent != tt.parent || tt.img.Dockerfile != tt.dfile {
			t.Errorf("image %s: key=%q name=%q parent=%q dockerfile=%q, want %q %q %q %q",
				tt.name, tt.img.Key, tt.img.Name, tt.img.Parent, tt.img.Dockerfile, tt.key, tt.name, tt.parent, tt.dfile)
		}
	}
}

// Tags: [url/]owner/<name>:<version>; the owner is required.
func TestNames_Tags(t *testing.T) {
	for _, tt := range []struct {
		registry config.RegistryConfig
		want     string
	}{
		{config.RegistryConfig{Owner: "acme"}, "acme/ubuntu_golang:1.23.6"},
		{config.RegistryConfig{URL: "registry.example.com", Owner: "acme"}, "registry.example.com/acme/ubuntu_golang:1.23.6"},
	} {
		if got := tt.registry.Tag("ubuntu_golang", "1.23.6"); got != tt.want {
			t.Errorf("%+v: Tag = %q, want %q", tt.registry, got, tt.want)
		}
	}
	if err := loadErr(t, "images:\n  app:\n    version: 1.0.0\n"); err == nil ||
		!strings.Contains(err.Error(), "config.registry.owner is required") {
		t.Errorf("without an owner: load error = %v, want the owner requirement", err)
	}
}

// Every image is checked when the config loads, and every problem is reported
// together, each with its file and image.
func TestNames_InvalidImages(t *testing.T) {
	for _, tt := range []struct {
		name, config, want string
	}{
		{"underscore in a key", "images:\n  my_app:\n    version: 1.0.0\n",
			`config.yaml: image "my_app": invalid image key "my_app": use lowercase letters and digits, optionally joined by single "-"`},
		{"uppercase key", "images:\n  base:\n    version: 1.0.0\n    images:\n      App:\n        version: 1.0.0\n",
			`image "base_App": invalid image key "App"`},
		{"leading dash", "images:\n  -app:\n    version: 1.0.0\n", `invalid image key "-app"`},
		{"missing version", "images:\n  app:\n    base_image: alpine:3.20\n", `image "app": missing version`},
		{"empty entry", "images:\n  app:\n", `image "app": missing version`},
		{"not a version", "images:\n  app:\n    version: latest\n", `image "app": invalid version "latest"`},
		{"build metadata is not a tag", "images:\n  app:\n    version: 1.0.0+build1\n", `invalid version "1.0.0+build1"`},
		{"tag too long", "images:\n  app:\n    version: 1.0.0-" + strings.Repeat("a", 130) + "\n", `invalid version "1.0.0-aaa`},
		{"base_image on a child", "images:\n  base:\n    version: 1.0.0\n    images:\n      app:\n        version: 1.0.0\n        base_image: alpine:3.20\n",
			`image "base_app": base_image is only for root images; a child is built FROM its parent "base"`},
		{"architecture the parent lacks", "config:\n  architectures: [linux/amd64]\n" +
			"images:\n  base:\n    version: 1.0.0\n    images:\n      app:\n        version: 1.0.0\n        architectures: [linux/amd64, linux/arm64]\n",
			`image "base_app": architecture linux/arm64 is not one its parent "base" is built for (linux/amd64)`},
		{"architectures under a parent without any",
			"images:\n  base:\n    version: 1.0.0\n    images:\n      app:\n        version: 1.0.0\n        architectures: [linux/arm64]\n",
			`image "base_app": architectures linux/arm64 set, but its parent "base" has none (it builds for the builder's own platform)`},
		{"repository too long", "config:\n  registry:\n    owner: test\nimages:\n  " + strings.Repeat("a", 251) + ":\n    version: 1.0.0\n", "is longer than 255 characters"},
		{"invalid task_timeout", "config:\n  task_timeout: soon\nimages: {}\n", `invalid task_timeout "soon": want a positive duration`},
		{"zero task_timeout", "config:\n  task_timeout: 0s\nimages: {}\n", `invalid task_timeout "0s"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := loadErr(t, tt.config); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("load error = %v, want one containing %q", err, tt.want)
			}
		})
	}

	// All of a config's problems at once.
	err := loadErr(t, "config:\n  registry:\n    owner: test\nimages:\n  my_app:\n    version: latest\n  ok:\n    version: 1.0.0\n")
	for _, want := range []string{`invalid image key "my_app"`, `invalid version "latest"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
}

// A child may narrow its parent's architectures (and its own children inherit
// the narrowed list).
func TestNames_ChildNarrowsArchitectures(t *testing.T) {
	cfg := examples.Files(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\n  architectures: [linux/amd64, linux/arm64]\n" +
			"images:\n  base:\n    version: 1.0.0\n    images:\n" +
			"      agent:\n        version: 1.0.0\n        architectures: [linux/amd64]\n        images:\n" +
			"          app:\n            version: 1.0.0\n",
	})
	app := cfg.Sources[config.MainSource].Images["base"].Images["agent"].Images["app"]
	if got := strings.Join(app.Architectures, ","); got != "linux/amd64" {
		t.Errorf("base_agent_app architectures = %s, want linux/amd64", got)
	}
}

// Without global architectures, a root may set its own: its tree builds for
// them, and a child may narrow them. Another root without any builds for the
// builder's own platform, and so do its children.
func TestNames_RootArchitecturesWithoutGlobal(t *testing.T) {
	cfg := examples.Files(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\n" +
			"images:\n  multi:\n    version: 1.0.0\n    architectures: [linux/amd64, linux/arm64]\n    images:\n" +
			"      all:\n        version: 1.0.0\n" +
			"      amd:\n        version: 1.0.0\n        architectures: [linux/amd64]\n" +
			"  native:\n    version: 1.0.0\n    images:\n      app:\n        version: 1.0.0\n",
	})
	images := cfg.Sources[config.MainSource].Images
	for _, tt := range []struct {
		name string
		img  *config.ImageConfig
		want string
	}{
		{"multi_all", images["multi"].Images["all"], "linux/amd64,linux/arm64"},
		{"multi_amd", images["multi"].Images["amd"], "linux/amd64"},
		{"native", images["native"], ""},
		{"native_app", images["native"].Images["app"], ""},
	} {
		if got := strings.Join(tt.img.Architectures, ","); got != tt.want {
			t.Errorf("%s architectures = %q, want %q", tt.name, got, tt.want)
		}
	}
}
