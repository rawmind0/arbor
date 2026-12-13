package config

import (
	"fmt"
	"regexp"
)

// NameSeparator joins the levels of an image's name: a child's name is its
// parent's name, NameSeparator and its own key (ubuntu → golang → api is
// "ubuntu_golang_api"). Keys can't contain it, so a name maps back to exactly
// one place in the hierarchy.
const NameSeparator = "_"

// keyRe is an image key: lowercase letters and digits, optionally joined by
// single "-" (never "_", the level separator). Composed with NameSeparator it
// stays a valid repository path component.
var keyRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// versionRe is an image version: an optional "v", one to three dot-separated
// numbers and an optional "-suffix" (e.g. "22.04.1", "v1.2", "1.2.3-alpine").
// It is also a valid image tag ("+" build metadata is not).
var versionRe = regexp.MustCompile(`^(v?)(\d+)(?:\.(\d+))?(?:\.(\d+))?(-[A-Za-z0-9_.-]+)?$`)

// Image reference limits (OCI distribution): a tag is at most 128 characters,
// a repository name (registry and owner included) at most 255.
const (
	maxTagLength  = 128
	maxRepoLength = 255
)

// Version is an image version split into its parts, as written.
type Version struct {
	Prefix              string // "v" or ""
	Major, Minor, Patch string // digits as written ("04" keeps its zero); Minor/Patch may be ""
	Suffix              string // "-alpine" or ""
}

// ParseVersion splits an image version into its parts (see versionRe).
func ParseVersion(v string) (Version, error) {
	if v == "" {
		return Version{}, fmt.Errorf("missing version")
	}
	m := versionRe.FindStringSubmatch(v)
	if m == nil || len(v) > maxTagLength {
		return Version{}, fmt.Errorf("invalid version %q: want major[.minor[.patch]], optionally with a \"v\" prefix and a \"-suffix\" (e.g. 1.2.3, v1.2, 22.04.1-alpine)", v)
	}
	return Version{Prefix: m[1], Major: m[2], Minor: m[3], Patch: m[4], Suffix: m[5]}, nil
}

// checkKey reports whether key is a valid image key (see keyRe).
func checkKey(key string) error {
	if keyRe.MatchString(key) {
		return nil
	}
	return fmt.Errorf("invalid image key %q: use lowercase letters and digits, optionally joined by single \"-\" (%q separates the hierarchy levels of a name)", key, NameSeparator)
}
