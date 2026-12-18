//go:build unix

package cmd

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// signalHelper, when set, makes this test binary act as a build waiting under
// stopOnSignal (see TestStopOnSignal).
const signalHelper = "ARBOR_TEST_SIGNAL_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(signalHelper) == "1" {
		ctx, stop := stopOnSignal(context.Background(), os.Stdout)
		defer stop()
		printLine(os.Stdout, "ready")
		<-ctx.Done()
		printLine(os.Stdout, "cancelled")
		select {} // a build still stopping: only a second signal ends it
	}
	os.Exit(m.Run())
}

// The first Ctrl-C cancels the build (the executor then stops it gracefully);
// a second one kills arbor at once, with status 130.
func TestStopOnSignal(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), signalHelper+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(stdout)
	expect := func(want string) {
		t.Helper()
		line, err := lines.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) || !strings.Contains(line, want) {
			t.Fatalf("got %q (%v), want a line with %q", line, err, want)
		}
	}

	expect("ready")
	_ = cmd.Process.Signal(syscall.SIGINT)
	expect("Stopping the build")
	expect("cancelled")
	_ = cmd.Process.Signal(syscall.SIGINT)
	expect("Killing the build")

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 130 {
			t.Fatalf("exit = %v, want status 130", err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the second signal did not end arbor")
	}
}
