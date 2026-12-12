package config_test

import (
	"testing"

	"github.com/rawmind0/arbor/internal/config"
)

func TestRegistryTags(t *testing.T) {
	withURL := config.RegistryConfig{URL: "docker.io", Owner: "myorg"}
	if got := withURL.Tag("base", "1.0.0"); got != "docker.io/myorg/base:1.0.0" {
		t.Errorf("Tag() = %q", got)
	}
	// Empty URL falls back to "<owner>/<name>"
	noURL := config.RegistryConfig{Owner: "myorg"}
	if got := noURL.Tag("base", "1.0.0"); got != "myorg/base:1.0.0" {
		t.Errorf("Tag() without url = %q", got)
	}
}
