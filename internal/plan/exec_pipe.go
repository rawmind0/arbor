package plan

import (
	"io"
	"os"
	"os/exec"
	"time"
)

// pipeOutput gives cmd's output writers (Stdout and Stderr, one pipe when they
// are the same writer) a pipe arbor reads itself, instead of exec's, whose end
// exec waits for with WaitDelay. started is called once cmd has started, and
// finish once it has exited (or failed to start): it reads what is left for
// outputWaitDelay at most, then closes the pipe, so a process that still holds
// it doesn't keep the step waiting. Writers that are files (or nil) are left
// as they are.
func pipeOutput(cmd *exec.Cmd) (started, finish func(), err error) {
	type pipe struct {
		r, w *os.File
		dst  io.Writer
		done chan struct{}
	}
	var pipes []*pipe
	attach := func(dst io.Writer) (*os.File, error) {
		if dst == nil {
			return nil, nil
		}
		if f, ok := dst.(*os.File); ok {
			return f, nil
		}
		for _, p := range pipes {
			if p.dst == dst {
				return p.w, nil
			}
		}
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		pipes = append(pipes, &pipe{r: r, w: w, dst: dst, done: make(chan struct{})})
		return w, nil
	}
	closeAll := func() {
		for _, p := range pipes {
			_ = p.r.Close()
			_ = p.w.Close()
		}
	}
	stdout, err := attach(cmd.Stdout)
	if err != nil {
		return nil, nil, err
	}
	stderr, err := attach(cmd.Stderr)
	if err != nil {
		closeAll()
		return nil, nil, err
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}

	copying := false
	started = func() {
		copying = true
		for _, p := range pipes {
			_ = p.w.Close() // the child has its copy: EOF once it (and what it started) exits
			go func(p *pipe) {
				defer close(p.done)
				_, _ = io.Copy(p.dst, p.r)
			}(p)
		}
	}
	finish = func() {
		if !copying {
			closeAll()
			return
		}
		timeout := time.After(outputWaitDelay)
		for _, p := range pipes {
			select {
			case <-p.done:
			case <-timeout:
				// Still held open by what the step left behind: stop
				// reading (closing the read ends ends the copies).
				for _, q := range pipes {
					_ = q.r.Close()
				}
				<-p.done
			}
		}
		for _, p := range pipes {
			_ = p.r.Close()
		}
	}
	return started, finish, nil
}
