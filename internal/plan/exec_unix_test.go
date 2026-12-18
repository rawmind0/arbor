//go:build unix

package plan

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A step stopped by the task timeout gets SIGTERM first, so a builder can clean
// up (buildah/podman remove their working containers). Even when it then exits
// with status 0, the build fails as timed out.
func TestExecutor_TimeoutSendsSIGTERMFirst(t *testing.T) {
	p := shellPlan([3]string{"a", "", `trap 'echo cleaning up; exit 0' TERM; sleep 30 & wait`})
	results, err := NewExecutor(1, 200*time.Millisecond).Execute(context.Background(), p)
	if err == nil {
		t.Fatal("expected an error from the timed-out build")
	}
	r := byImage(results)["a"]
	if r.Error == nil || !strings.Contains(r.Error.Error(), "timed out after") {
		t.Fatalf("expected a timeout error, got %v", r.Error)
	}
	if !strings.Contains(r.Output, "cleaning up") {
		t.Fatalf("the step did not get SIGTERM; output: %q", r.Output)
	}
}

// A step that ignores SIGTERM is killed (with everything it started) once the
// grace period has passed.
func TestExecutor_TimeoutKillsAfterGracePeriod(t *testing.T) {
	old := stopGracePeriod
	stopGracePeriod = 300 * time.Millisecond
	t.Cleanup(func() { stopGracePeriod = old })

	p := shellPlan([3]string{"a", "", `trap '' TERM; sleep 30`})
	start := time.Now()
	results, err := NewExecutor(1, 100*time.Millisecond).Execute(context.Background(), p)
	if err == nil {
		t.Fatal("expected an error from the timed-out build")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the step was not killed after the grace period (took %s)", elapsed)
	}
	if r := byImage(results)["a"]; r.Error == nil || !strings.Contains(r.Error.Error(), "timed out after") {
		t.Fatalf("expected a timeout error, got %v", r.Error)
	}
}

// Ctrl-C/SIGTERM to arbor (a cancelled run) stops a running step the same way:
// SIGTERM first, so it can clean up; its build fails as cancelled.
func TestExecutor_CancelSendsSIGTERMFirst(t *testing.T) {
	p := shellPlan([3]string{"a", "", `trap 'echo cleaning up; exit 0' TERM; sleep 30 & wait`})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	results, err := NewExecutor(1, 10*time.Second).Execute(ctx, p)
	if err == nil {
		t.Fatal("expected the cancellation error")
	}
	r := byImage(results)["a"]
	if r.Error == nil || strings.Contains(r.Error.Error(), "timed out") {
		t.Fatalf("expected a cancellation (not a timeout) error, got %v", r.Error)
	}
	if !strings.Contains(r.Output, "cleaning up") {
		t.Fatalf("the step did not get SIGTERM; output: %q", r.Output)
	}
}

// KillAll (a second Ctrl-C) kills the running steps at once, even one that
// ignores SIGTERM, without waiting for the grace period.
func TestKillAll(t *testing.T) {
	p := shellPlan([3]string{"a", "", `trap '' TERM; sleep 30`})
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := NewExecutor(1, time.Minute).Execute(context.Background(), p)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond) // let the step start
	KillAll()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected the killed build to fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("KillAll did not stop the step")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("took %s", elapsed)
	}
}

// Once a stopped step has exited, its pending SIGKILL is not left behind: what
// it left in its group is killed right away, and no timer fires later.
func TestStoppedStepLeavesNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "survived")
	// The shell exits on SIGTERM; its child ignores SIGTERM, holds the step's
	// output and would write the marker a second later. The step still ends
	// right away (not after the grace period).
	script := `(trap '' TERM; sleep 1; touch ` + marker + `) & trap 'exit 0' TERM; wait`
	p := shellPlan([3]string{"a", "", script})
	start := time.Now()
	_, _ = NewExecutor(1, 200*time.Millisecond).Execute(context.Background(), p)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the stopped step took %s to end", elapsed)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a process of the stopped step kept running")
	}
}

// A step that exits on its own while a process it started still holds its
// output ends outputWaitDelay later, not after the stop grace period, with its
// output kept. The process is left running (a builder may leave one on
// purpose).
func TestStepExitWithLeftoverOutputHolder(t *testing.T) {
	oldGrace, oldWait := stopGracePeriod, outputWaitDelay
	stopGracePeriod, outputWaitDelay = 20*time.Second, 300*time.Millisecond
	t.Cleanup(func() { stopGracePeriod, outputWaitDelay = oldGrace, oldWait })

	p := shellPlan([3]string{"a", "", `sleep 30 & echo "leftover $!"; echo done`})
	start := time.Now()
	results, err := NewExecutor(1, time.Minute).Execute(context.Background(), p)
	elapsed := time.Since(start)
	r := byImage(results)["a"]

	var pid int
	for _, line := range strings.Split(r.Output, "\n") {
		if rest, ok := strings.CutPrefix(line, "leftover "); ok {
			pid, _ = strconv.Atoi(rest)
		}
	}
	if pid > 0 {
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	}
	if err != nil || r.Error != nil {
		t.Fatalf("Execute = %v, result error = %v", err, r.Error)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("the step took %s to end: it waited for the leftover's output", elapsed)
	}
	if !strings.Contains(r.Output, "done") || pid == 0 {
		t.Fatalf("output lost: %q", r.Output)
	}
	if syscall.Kill(pid, 0) != nil {
		t.Error("the leftover process was killed after a normal exit")
	}
}
