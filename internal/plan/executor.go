package plan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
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
type Executor struct {
	workers     int
	taskTimeout time.Duration

	// Output receives the live output of every build step, each line
	// prefixed with "[<image>] ". nil discards it (the output is still
	// collected in each ExecutionResult).
	Output io.Writer
}

// ExecutionResult is the outcome of one command of the plan. Execute returns
// exactly one per command: built (Error nil), already available (Available
// set: a conditional parent, see BuildCommand.OnlyIfMissing), failed (Error
// set), or skipped (Skipped set, with Error saying why: a parent that was not
// built, or a cancelled run).
type ExecutionResult struct {
	Command   *BuildCommand
	StartTime time.Time
	EndTime   time.Time
	Output    string
	Error     error
	Skipped   bool
	Available bool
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
type node struct {
	cmd    *BuildCommand
	parent *node // the node of cmd.DependsOn, nil for none
	done   chan struct{}
	built  bool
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

// Execute runs the plan: the registry login first (aborting the run if it
// fails), then every command. It returns one result per command, and an error
// when any command failed or ctx was cancelled.
func (e *Executor) Execute(ctx context.Context, plan *BuildPlan) ([]ExecutionResult, error) {
	if err := plan.Validate(); err != nil {
		return nil, fmt.Errorf("invalid plan: %w", err)
	}
	if len(plan.Login) > 0 {
		if _, err := e.runSteps(ctx, "login", plan.Login); err != nil {
			return nil, fmt.Errorf("registry login failed: %w", err)
		}
	}

	nodes, err := schedule(plan)
	if err != nil {
		return nil, fmt.Errorf("invalid plan: %w", err)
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
			skip := func(err error) {
				record(ExecutionResult{Command: n.cmd, Error: err, Skipped: true})
			}

			if p := n.parent; p != nil {
				select {
				case <-p.done:
				case <-ctx.Done():
					skip(ctx.Err())
					return
				}
				if !p.built {
					skip(fmt.Errorf("not built: its parent %s was not built", p.cmd.ImageTag))
					return
				}
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				skip(ctx.Err())
				return
			}
			defer func() { <-slots }()
			if err := ctx.Err(); err != nil {
				skip(err)
				return
			}

			r := e.run(ctx, n.cmd)
			n.built = r.Error == nil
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

// run builds one command: its steps in order, within the task timeout.
func (e *Executor) run(ctx context.Context, cmd *BuildCommand) ExecutionResult {
	taskCtx, cancel := context.WithTimeout(ctx, e.taskTimeout)
	defer cancel()

	r := ExecutionResult{Command: cmd, StartTime: time.Now()}
	if len(cmd.OnlyIfMissing) > 0 {
		if e.available(taskCtx, cmd.OnlyIfMissing) {
			log.Info().Str("image", cmd.ImageTag).Msg("already available: using it, not built")
			r.Available, r.EndTime = true, time.Now()
			return r
		}
		log.Info().Str("image", cmd.ImageTag).Msg("not available locally or in the registry: building it")
	}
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
		cmd.Env = os.Environ()
		killTreeOnCancel(cmd)
		cmd.WaitDelay = outputWaitDelay
		if cmd.Run() == nil {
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
		cmd.Env = os.Environ()
		killTreeOnCancel(cmd)
		cmd.WaitDelay = outputWaitDelay
		cmd.Stdout = sink // the same writer for both: exec serializes its writes
		cmd.Stderr = sink
		err := cmd.Run()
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

// outputWaitDelay bounds how long a killed step's output is still read: a
// process that escaped the kill must not keep the build waiting.
const outputWaitDelay = 2 * time.Second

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
