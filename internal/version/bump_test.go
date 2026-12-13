package version

import (
	"testing"
)

// Bump edits the tag as written: zero-padding, prefix and suffix are kept.
func TestBump(t *testing.T) {
	tests := []struct {
		version string
		minor   bool
		want    string
	}{
		{"1.0.1", false, "1.0.2"},
		{"1.0.1", true, "1.1.0"},
		{"22.04.1", false, "22.04.2"}, // Ubuntu-style: zero-padded minor kept
		{"22.04.1", true, "22.05.0"},
		{"22.09.9", false, "22.09.10"},
		{"22.04.09", false, "22.04.10"},
		{"22.04.09", true, "22.05.00"},
		{"22.04", false, "22.04.1"}, // two-part tag gets a patch number
		{"22", false, "22.0.1"},
		{"v1.2.3", false, "v1.2.4"},
		{"v1.0.0", true, "v1.1.0"},
		{"1.2.3-alpine", false, "1.2.4-alpine"},
		{"1.2.3-rc.1", false, "1.2.4-rc.1"},
		{"1.23.6", false, "1.23.7"},
	}
	for _, tt := range tests {
		got, err := Bump(tt.version, tt.minor)
		if err != nil || got != tt.want {
			t.Errorf("Bump(%q, minor=%v) = %q, %v; want %q", tt.version, tt.minor, got, err, tt.want)
		}
	}
	// Not versions, or not valid image tags ("+" is not allowed in a tag).
	for _, v := range []string{"", "latest", "20.04.x", "1.2.3.4", "1.2.3alpine", "1.0.0+build123", "a.2.3"} {
		if got, err := Bump(v, false); err == nil {
			t.Errorf("Bump(%q) = %q, want an error", v, got)
		}
	}
}
