//go:build !unix

package plan

import (
	"os"
	"os/exec"
	"sync"
)

// running holds the process of every step being run, for KillAll.
var running = struct {
	sync.Mutex
	procs map[*os.Process]bool
}{procs: map[*os.Process]bool{}}

// runCmd runs cmd and waits for it, with exec's default stop: only the process
// itself is killed. Its output is read for outputWaitDelay at most once it has
// exited (see pipeOutput), so a process it left behind holding the output
// doesn't keep it waiting, or fail it.
func runCmd(cmd *exec.Cmd) error {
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
	running.Lock()
	running.procs[cmd.Process] = true
	running.Unlock()
	err = cmd.Wait()
	running.Lock()
	delete(running.procs, cmd.Process)
	running.Unlock()
	finish()
	return err
}

// KillAll kills every step still running, at once.
func KillAll() {
	running.Lock()
	defer running.Unlock()
	for p := range running.procs {
		_ = p.Kill()
	}
}
