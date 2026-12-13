package builder

import (
	"fmt"
	"hash/fnv"
)

const (
	// MockDryRunPrefix starts the line a dry-run step prints instead of
	// running: "[DRY-RUN] Would execute: {<the real command>}".
	MockDryRunPrefix = "[DRY-RUN]"
	// MockSuccessMarker is printed when a dry-run step succeeds.
	MockSuccessMarker = "[DRY-RUN] SUCCESS"
	// MockErrorMarker starts the line a simulated failure prints (stderr).
	MockErrorMarker = "[DRY-RUN] ERROR:"
)

// mockDelay is how long each dry-run step pretends to work, so a dry run
// shows the scheduling (parallel siblings, children after their parent).
const mockDelay = "0.1"

// MockBuilder wraps a real builder for dry runs: each of its steps prints the
// real command instead of running it.
type MockBuilder struct {
	RealBuilder Builder
	// Fail simulates failures (--with-errors): the build of about half the
	// images fails. Which ones depends only on their tag, so a run is
	// reproducible.
	Fail bool
}

// BuildSteps returns the real builder's steps, each printing its command.
func (m *MockBuilder) BuildSteps(opts BuildOptions) []Step {
	steps := m.RealBuilder.BuildSteps(opts)
	wrapped := make([]Step, len(steps))
	for i, step := range steps {
		fail := m.Fail && !step.IgnoreError && i == len(steps)-1 && failsByTag(opts.ImageTag)
		wrapped[i] = Step{Args: mockStep(step.Args, fail), IgnoreError: step.IgnoreError}
	}
	return wrapped
}

// LoginCommand returns the real login, printed (it never fails).
func (m *MockBuilder) LoginCommand(url string) Step {
	return Step{Args: mockStep(m.RealBuilder.LoginCommand(url).Args, false)}
}

// AvailableSteps print the real checks and report the tag as not available,
// so a dry run shows the conditional parents being built.
func (m *MockBuilder) AvailableSteps(tag string, push bool) []Step {
	real := m.RealBuilder.AvailableSteps(tag, push)
	steps := make([]Step, len(real))
	for i, step := range real {
		steps[i] = Step{Args: []string{"sh", "-c", fmt.Sprintf("printf '%%s\\n' %s; exit 1",
			ShellQuote(MockDryRunPrefix+" Would check: {"+ShellJoin(step.Args)+"}"))}}
	}
	return steps
}

// Validate needs nothing: a dry run runs no builder.
func (m *MockBuilder) Validate() error {
	return nil
}

// failsByTag picks the images whose dry-run build fails: those whose tag
// hashes to an odd number (about half, always the same ones).
func failsByTag(tag string) bool {
	h := fnv.New32a()
	_, _ = h.Write([]byte(tag))
	return h.Sum32()%2 == 1
}

// mockStep is a shell step that prints the real command (quoted, so its
// arguments are shown and never interpreted), waits mockDelay and succeeds,
// or with fail reports a simulated build failure.
func mockStep(real []string, fail bool) []string {
	script := fmt.Sprintf("printf '%%s\\n' %s && sleep %s && ", ShellQuote(MockDryRunPrefix+" Would execute: {"+ShellJoin(real)+"}"), mockDelay)
	if fail {
		script += fmt.Sprintf("printf '%%s\\n' %s >&2 && exit 1", ShellQuote(MockErrorMarker+" simulated build failure"))
	} else {
		script += fmt.Sprintf("printf '%%s\\n' %s", ShellQuote(MockSuccessMarker))
	}
	return []string{"sh", "-c", script}
}
