//go:build unix

package plan

import (
	"os/exec"
	"syscall"
)

// killTreeOnCancel runs cmd in its own process group and, when its context is
// done (timeout or cancelled run), kills the whole group: a step run through
// `sh -c`, or a builder with helper processes, leaves no process behind that
// keeps running or holds the output open.
func killTreeOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
