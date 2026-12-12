package version

import (
	"fmt"
	"strconv"

	"github.com/rawmind0/arbor/internal/config"
)

// Bump returns version with its patch (or, when minor is true, its minor)
// number incremented, editing the tag as written: image tags are not strict
// semver, so each number keeps its zero-padding ("22.04.1" → "22.04.2", minor
// "22.05.0"), a missing patch number is added ("22.04" → "22.04.1"), and any
// "v" prefix or suffix ("-alpine") is kept.
func Bump(version string, minor bool) (string, error) {
	v, err := config.ParseVersion(version)
	if err != nil {
		return "", err
	}
	if v.Minor == "" {
		v.Minor = "0"
	}
	if v.Patch == "" {
		v.Patch = "0"
	}
	if minor {
		v.Minor = increment(v.Minor)
		v.Patch = fmt.Sprintf("%0*d", len(v.Patch), 0)
	} else {
		v.Patch = increment(v.Patch)
	}
	return v.Prefix + v.Major + "." + v.Minor + "." + v.Patch + v.Suffix, nil
}

// increment adds one to a decimal number, keeping its zero-padding width.
func increment(n string) string {
	v, _ := strconv.ParseUint(n, 10, 64) // digits only, guaranteed by ParseVersion
	return fmt.Sprintf("%0*d", len(n), v+1)
}
