//go:build !unix

package plan

import "os/exec"

// killTreeOnCancel keeps exec's default: only the process itself is killed.
func killTreeOnCancel(*exec.Cmd) {}
