package main

import (
	"github.com/rawmind0/arbor/cmd"
	"github.com/rawmind0/arbor/internal/logging"
)

// Set at build time by goreleaser (-X main.Version=... etc.).
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

func init() {
	// Sensible default until the --log-level flag is parsed (see cmd PersistentPreRun)
	logging.Configure(logging.DefaultLevel())
}

func main() {
	cmd.SetVersion(Version, Commit, Date)
	cmd.Execute()
}
