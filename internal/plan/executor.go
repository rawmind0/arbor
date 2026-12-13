package plan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/internal/config"
)

// Executor runs a build plan. Every image starts as soon as the image it is
// built FROM (BuildCommand.DependsOn) has been built, with at most workers
// builds at a time across all queues. When an image fails, only its
// descendants are skipped; every other image still builds.
//
// A conditional image (BuildCommand.OnlyIfMissing, an unchanged parent a
// --changed-only plan needs) runs only when a child asks for it: a child that
// is built always does, a conditional child only when it is missing itself. It
// checks its own availability first, without waiting for its parent, and asks
// for its parent only when it has to be built. So an available image ends the
// chain: nothing above it is checked or built, and nothing above it can make it
// fail.
type Executor struct {
	workers     int
	taskTimeout time.Duration

	// Output receives the live output of every build step, each line
	// prefixed with "[<image>] ". nil discards it (the output is still
	// collected in each ExecutionResult).
	Output io.Writer

	// Dir is the directory every step runs in: the repository root for a
	// plan with repository paths (see PlanMetadata.RepoPaths). "" is the
	// working directory.
	Dir string
}

// loginTimeout is the time limit for the registry login. A variable so tests
// can shorten it.
var loginTimeout = 2 * time.Minute

// ExecutionResult is the outcome of one command of the plan. Execute returns
// exactly one per command: built (Error nil), already available (Available
// set: a conditional parent, see BuildCommand.OnlyIfMissing), not needed
// (NotNeeded set: a conditional parent none of its children asked for, as
// they were available), failed (Error set), or skipped (Skipped set, with
// Error saying why: a parent that was not built, or a cancelled run).
type ExecutionResult struct {
	Command   *BuildCommand
	StartTime time.Time
	EndTime   time.Time
	Output    string
	Error     error
	Skipped   bool
	Available bool
	NotNeeded bool
}

// NewExecutor creates an executor running up to workers builds at a time
// (at least 1), each limited to taskTimeout (config.DefaultTaskTimeout when 0).
func NewExecutor(workers int, taskTimeout time.Duration) *Executor {
	if workers <= 0 {
		workers = 1
	}
	if taskTimeout <= 0 {
		taskTimeout = config.DefaultTaskTimeout
	}
	return &Executor{workers: workers, taskTimeout: taskTimeout}
}

// node is one command being scheduled: done is closed once it has a result,
// and built (set before done is closed) says whether its image exists for its
// children.
//
// A conditional node (see Executor) also waits for its children's demand:
// each child calls want exactly once, saying whether it needs the image.
// decided is closed at the first child that does, or once none of them does.
type node struct {
	cmd    *BuildCommand
	parent *node // the node of cmd.DependsOn, nil for none
	done   chan struct{}
	built  bool

	mu      sync.Mutex
	pending int  // children that haven't called want yet
	wanted  bool // a child needs the image
	decided chan struct{}
}

func (n *node) conditional() bool { return len(n.cmd.OnlyIfMissing) > 0 }

// want records one child's demand for n's image (see node).
func (n *node) want(needed bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.wanted {
		return
	}
	n.pending--
	if needed || n.pending == 0 {
		n.wanted = needed
		close(n.decided)
	}
}

// schedule returns a node per command of the plan, in plan order (each queue's
// commands are in build order, parents first), with every DependsOn resolved
// within its queue. It runs before any build starts, so an inconsistent plan
// fails without building anything.
func schedule(plan *BuildPlan) ([]*node, error) {
	var nodes []*node
	for qi := range plan.Queues {
		q := &plan.Queues[qi]
		byTag := make(map[string]*node, len(q.Commands))
		for ci := range q.Commands {
			n := &node{cmd: &q.Commands[ci], done: make(chan struct{})}
			if byTag[n.cmd.ImageTag] != nil {
				return nil, fmt.Errorf("queue %s: image %s is planned twice", q.ID, n.cmd.ImageTag)
			}
			byTag[n.cmd.ImageTag] = n
			nodes = append(nodes, n)
		}
		queued := nodes[len(nodes)-len(q.Commands):]
		for _, n := range queued {
			if dep := n.cmd.DependsOn; dep != "" {
				if n.parent = byTag[dep]; n.parent == nil {
					return nil, fmt.Errorf("queue %s: %s depends on %s, which is not in the queue", q.ID, n.cmd.ImageTag, dep)
				}
				n.parent.pending++
			}
		}
		// A conditional node no child depends on has no one to ask for it: it
		// runs as if asked (checked, built if missing).
		for _, n := range queued {
			n.decided = make(chan struct{})
			if n.pending == 0 {
				n.wanted = true
				close(n.decided)
			}
		}
		// A chain of parents longer than the queue loops: it would wait forever.
		for _, n := range queued {
			p := n.parent
			for i := 0; p != nil; i++ {
				if i == len(queued) {
					return nil, fmt.Errorf("queue %s: %s has a dependency cycle", q.ID, n.cmd.ImageTag)
				}
				p = p.parent
			}
		}
	}
	return nodes, nil
}

// Execute runs the plan: once it is checked, the registry login (within
// loginTimeout, aborting the run if it fails), then every command. It returns
// one result per command, and an error when any command failed or ctx was
// cancelled.
func (e *Executor) Execute(ctx context.Context, plan *BuildPlan) ([]ExecutionResult, error) {
	if err := plan.Validate(); err != nil {
		return nil, fmt.Errorf("invalid plan: %w", err)
	}
	nodes, err := schedule(plan)
	if err != nil {
		return nil, fmt.Errorf("invalid plan: %w", err)
	}
	if len(plan.Login) > 0 {
		loginCtx, cancel := context.WithTimeout(ctx, loginTimeout)
		_, err := e.runSteps(loginCtx, "login", plan.Login)
		timedOut := errors.Is(loginCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		if err != nil {
			if timedOut {
				err = fmt.Errorf("timed out after %s: %w", loginTimeout, err)
			}
			return nil, fmt.Errorf("registry login failed: %w", err)
		}
	}

	var (
		mu       sync.Mutex
		results  = make([]ExecutionResult, 0, len(nodes))
		failures []error
		wg       sync.WaitGroup
		slots    = make(chan struct{}, e.workers)
	)
	record := func(r ExecutionResult) {
		mu.Lock()
		defer mu.Unlock()
		results = append(results, r)
		if r.Error != nil && !r.Skipped {
			failures = append(failures, fmt.Errorf("%s: %w", r.Command.ImageTag, r.Error))
		}
	}

	for _, n := range nodes {
		wg.Add(1)
		go func(n *node) {
			defer wg.Done()
			defer close(n.done)
			r := e.runNode(ctx, n, slots)
			n.built = r.Error == nil && !r.NotNeeded
			record(r)
		}(n)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		log.Warn().Err(err).Msg("build cancelled")
		return results, err
	}
	return results, errors.Join(failures...)
}

// runNode runs one node once it may (see Executor) and returns its result.
// It holds a worker slot only while it checks or builds, never while it waits
// for its parent or its children, so a chain of conditional parents can't
// starve the workers.
func (e *Executor) runNode(ctx context.Context, n *node, slots chan struct{}) ExecutionResult {
	// Every node tells its parent, once, whether it needs the parent's image;
	// until it says so, a conditional parent waits.
	asked := false
	ask := func(needed bool) {
		if n.parent != nil && !asked {
			asked = true
			n.parent.want(needed)
		}
	}
	defer ask(false) // not built (not needed, available, cancelled): no demand
	skip := func(err error) ExecutionResult {
		return ExecutionResult{Command: n.cmd, Error: err, Skipped: true}
	}
	// withSlot runs fn holding a worker slot, or returns false when the run is
	// cancelled first.
	withSlot := func(fn func()) bool {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return false
		}
		defer func() { <-slots }()
		if ctx.Err() != nil {
			return false
		}
		fn()
		return true
	}

	if n.conditional() {
		select {
		case <-n.decided:
		case <-ctx.Done():
			return skip(ctx.Err())
		}
		if !n.wanted {
			log.Info().Str("image", n.cmd.ImageTag).Msg("not needed: its children are available")
			return ExecutionResult{Command: n.cmd, NotNeeded: true}
		}
		var r ExecutionResult
		var available bool
		if !withSlot(func() { r, available = e.check(ctx, n.cmd) }) {
			return skip(ctx.Err())
		}
		if available {
			return r
		}
	}

	ask(true)
	if p := n.parent; p != nil {
		select {
		case <-p.done:
		case <-ctx.Done():
			return skip(ctx.Err())
		}
		if !p.built {
			return skip(fmt.Errorf("not built: its parent %s was not built", p.cmd.ImageTag))
		}
	}
	var r ExecutionResult
	if !withSlot(func() { r = e.build(ctx, n.cmd) }) {
		return skip(ctx.Err())
	}
	return r
}

// check runs a conditional command's availability checks, within the task
// timeout: when the image is available, the result says so.
func (e *Executor) check(ctx context.Context, cmd *BuildCommand) (ExecutionResult, bool) {
	taskCtx, cancel := context.WithTimeout(ctx, e.taskTimeout)
	defer cancel()
	r := ExecutionResult{Command: cmd, StartTime: time.Now()}
	if !e.available(taskCtx, cmd.OnlyIfMissing) {
		log.Info().Str("image", cmd.ImageTag).Msg("not available: building it")
		return r, false
	}
	log.Info().Str("image", cmd.ImageTag).Msg("already available: using it, not built")
	r.Available, r.EndTime = true, time.Now()
	return r, true
}

// build runs one command's steps in order, within the task timeout.
func (e *Executor) build(ctx context.Context, cmd *BuildCommand) ExecutionResult {
	taskCtx, cancel := context.WithTimeout(ctx, e.taskTimeout)
	defer cancel()

	r := ExecutionResult{Command: cmd, StartTime: time.Now()}
	log.Info().Str("image", cmd.ImageTag).Msg("building")
	r.Output, r.Error = e.runSteps(taskCtx, cmd.ImageName, cmd.Steps)
	if r.Error != nil && errors.Is(taskCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		r.Error = fmt.Errorf("timed out after %s: %w", e.taskTimeout, r.Error)
	}
	r.EndTime = time.Now()
	return r
}

// available reports whether one of the checks succeeds (see
// BuildCommand.OnlyIfMissing). Their output is dropped: a failing check only
// means "not there".
func (e *Executor) available(ctx context.Context, checks []builder.Step) bool {
	for _, check := range checks {
		if len(check.Args) == 0 {
			continue
		}
		cmd := exec.CommandContext(ctx, check.Args[0], check.Args[1:]...)
		cmd.Dir = e.Dir
		if runCmd(cmd) == nil {
			return true
		}
	}
	return false
}

// runSteps runs an ordered sequence of steps, stopping at the first failure
// (except of an IgnoreError step), and returns their combined output. Each
// command inherits the process environment (so registry credentials are
// visible); its output is also streamed to e.Output, prefixed with "[name] ".
// An IgnoreError step's output is kept only when it succeeds.
func (e *Executor) runSteps(ctx context.Context, name string, steps []builder.Step) (string, error) {
	var out bytes.Buffer
	var live *prefixWriter
	if e.Output != nil {
		live = &prefixWriter{w: e.Output, prefix: "[" + name + "] "}
		defer live.flush()
	}

	for _, step := range steps {
		if len(step.Args) == 0 {
			continue
		}
		var stepOut bytes.Buffer
		var sink io.Writer = &stepOut
		if live != nil && !step.IgnoreError {
			sink = io.MultiWriter(&stepOut, live)
		}
		cmd := exec.CommandContext(ctx, step.Args[0], step.Args[1:]...)
		cmd.Dir = e.Dir
		cmd.Stdout = sink // the same writer for both: exec serializes its writes
		cmd.Stderr = sink
		err := runCmd(cmd)
		if step.IgnoreError {
			if err != nil {
				if ctx.Err() != nil {
					return out.String(), err // cancelled, not an expected failure
				}
				continue
			}
			if live != nil {
				_, _ = live.Write(stepOut.Bytes())
			}
		}
		out.Write(stepOut.Bytes())
		if err != nil {
			return out.String(), err
		}
	}
	return out.String(), nil
}

// outputWaitDelay bounds how long a step's output is still read once it has
// exited (or been killed): a process it left behind that still holds the
// output must not keep the build waiting. A variable so tests can shorten it.
var outputWaitDelay = 2 * time.Second

// outputMu serializes the live output of every build, so the lines of
// concurrent builds interleave but never mix within a line.
var outputMu sync.Mutex

// prefixWriter writes complete lines to w, each prefixed with prefix.
type prefixWriter struct {
	w      io.Writer
	prefix string
	buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 {
			return len(b), nil
		}
		p.emit(string(p.buf[:i]))
		p.buf = p.buf[i+1:]
	}
}

// flush writes a trailing partial line, if any.
func (p *prefixWriter) flush() {
	if len(p.buf) > 0 {
		p.emit(string(p.buf))
		p.buf = nil
	}
}

func (p *prefixWriter) emit(line string) {
	outputMu.Lock()
	defer outputMu.Unlock()
	_, _ = io.WriteString(p.w, p.prefix+strings.TrimRight(line, "\r")+"\n")
}
