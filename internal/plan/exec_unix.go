//go:build unix

package plan

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// stopGracePeriod is how long a stopped step (timeout or cancelled run) has to
// exit after SIGTERM before its process group is killed. buildah and podman
// build inside their own process: SIGTERM lets them remove their working
// containers and release their storage locks. docker only asks the daemon to
// build, and cancels that build on SIGTERM. A variable so tests can shorten it.
var stopGracePeriod = 10 * time.Second

// running holds the process group of every step being run, for KillAll.
var running = struct {
	sync.Mutex
	groups map[int]bool
}{groups: map[int]bool{}}

// runCmd runs cmd in its own process group and waits for it. When its context
// is done (timeout or cancelled run) the whole group is stopped: SIGTERM
// first, SIGKILL after stopGracePeriod. A step run through `sh -c`, or a
// builder with helper processes, leaves no process behind that keeps running
// or holds the output open. Once the step has exited, the pending SIGKILL is
// replaced by an immediate one for whatever it left in its group, so no timer
// outlives the step.
//
// A step that exits on its own may leave a process that still holds its
// output (a background helper): its output is read for outputWaitDelay more,
// then no longer, so the step ends then (see pipeOutput). Such a process is
// not killed: a builder may leave one on purpose (rootless podman's pause
// process), and other builds may rely on it.
func runCmd(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var (
		mu   sync.Mutex
		kill *time.Timer // set once the step is being stopped
	)
	grace := stopGracePeriod
	cmd.Cancel = func() error {
		group := -cmd.Process.Pid
		mu.Lock()
		kill = time.AfterFunc(grace, func() { _ = syscall.Kill(group, syscall.SIGKILL) })
		mu.Unlock()
		return syscall.Kill(group, syscall.SIGTERM)
	}
	// The grace period is the kill timer's job, and the output wait
	// pipeOutput's: exec's own WaitDelay would apply one delay to both (a step
	// that exits would wait the grace period for its output).
	cmd.WaitDelay = 0
	started, finish, err := pipeOutput(cmd)
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		finish()
		return err
	}
	started()
	pid := cmd.Process.Pid
	running.Lock()
	running.groups[pid] = true
	running.Unlock()

	err = cmd.Wait()

	running.Lock()
	delete(running.groups, pid)
	running.Unlock()
	mu.Lock()
	if kill != nil && kill.Stop() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	mu.Unlock()
	// Only now, once a stopped step's group is gone: what it left would
	// otherwise keep running while its output is read.
	finish()
	return err
}

// KillAll kills the process group of every step still running, at once (a
// second Ctrl-C: no grace period).
func KillAll() {
	running.Lock()
	defer running.Unlock()
	for pid := range running.groups {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}
