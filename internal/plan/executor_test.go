package plan

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rawmind0/arbor/internal/builder"
	"github.com/rawmind0/arbor/test/examples"
	"github.com/rawmind0/arbor/test/testutil"
)

func TestExecutor_Execute(t *testing.T) {
	t.Run("successful execution with mock builder", func(t *testing.T) {
		plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

		executor := NewExecutor(2, 10*time.Second)
		results, err := executor.Execute(context.Background(), plan)
		if err != nil {
			t.Fatalf("Execute failed: %v", err)
		}

		if len(results) != plan.GetTotalCommands() {
			t.Errorf("Expected %d results, got %d", plan.GetTotalCommands(), len(results))
		}
		// All should succeed with the mock builder.
		for _, result := range results {
			if result.Error != nil {
				t.Errorf("Unexpected error for %s: %v", result.Command.ImageTag, result.Error)
			}
		}
	})

	t.Run("execution with mock-error builder", func(t *testing.T) {
		plan := planFromExample(t, examples.Hierarchy, builder.ModeMockError)

		executor := NewExecutor(2, 10*time.Second)
		// mock-error surfaces failures as a returned error and stops the queue;
		// that error is expected here — we only inspect the per-result outcomes.
		results, _ := executor.Execute(context.Background(), plan)

		errorCount := 0
		for _, result := range results {
			if result.Error != nil {
				errorCount++
			}
		}
		t.Logf("Got %d errors out of %d commands with mock-error builder", errorCount, len(results))
	})

	t.Run("parallel execution within batch", func(t *testing.T) {
		// The hierarchy has sibling images that build in parallel within a batch.
		plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

		executor := NewExecutor(4, 10*time.Second)
		results, err := executor.Execute(context.Background(), plan)
		if err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		if len(results) != plan.GetTotalCommands() {
			t.Errorf("Expected %d results, got %d", plan.GetTotalCommands(), len(results))
		}
	})
}

func TestExecutor_EmptyPlan(t *testing.T) {
	// Generate a plan and then clear its queues to simulate an empty plan.
	plan := planFromExample(t, examples.Minimal, builder.ModeMock)
	plan.Queues = []Queue{}
	plan.Metadata.TotalImages = 0

	executor := NewExecutor(2, 10*time.Second)
	if _, err := executor.Execute(context.Background(), plan); err == nil {
		t.Fatal("Expected error for empty plan, but got none")
	}
}

func TestExecutor_ContextCancellation(t *testing.T) {
	// A multi-batch plan with a single worker runs long enough (mock builds
	// sleep) to be cancelled mid-flight.
	plan := planFromExample(t, examples.Hierarchy, builder.ModeMock)

	executor := NewExecutor(1, 10*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()

	if _, err := executor.Execute(ctx, plan); err == nil {
		t.Error("Expected context cancellation error")
	}
}

func TestExecutor_MultipleQueues(t *testing.T) {
	// Combine two single-source plans into one multi-queue plan.
	plan1 := planFromExample(t, examples.Hierarchy, builder.ModeMock)
	plan2 := planFromExample(t, examples.Minimal, builder.ModeMock)

	plan := &BuildPlan{
		Metadata: PlanMetadata{
			Version: FormatVersion,
			Builder: builder.BuilderDocker,
			Workers: 4,
		},
		Queues: []Queue{},
	}
	if len(plan1.Queues) > 0 {
		q := plan1.Queues[0]
		q.ID = "main"
		plan.Queues = append(plan.Queues, q)
		plan.Metadata.TotalImages += len(q.Commands)
	}
	if len(plan2.Queues) > 0 {
		q := plan2.Queues[0]
		q.ID = "secondary"
		plan.Queues = append(plan.Queues, q)
		plan.Metadata.TotalImages += len(q.Commands)
	}

	executor := NewExecutor(4, 10*time.Second)
	results, err := executor.Execute(context.Background(), plan)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if len(results) != plan.Metadata.TotalImages {
		t.Errorf("Expected %d results, got %d", plan.Metadata.TotalImages, len(results))
	}
	for _, result := range results {
		if result.Error != nil {
			t.Errorf("Unexpected error for %s: %v", result.Command.ImageTag, result.Error)
		}
	}
}

// A task that exceeds the task timeout must fail with a timeout error, and
// Execute must return. The executor used to drop the completion signal of a
// timed-out task about half the time, which hung the build forever.
func TestExecutor_TaskTimeout(t *testing.T) {
	for i := 0; i < 10; i++ {
		plan := &BuildPlan{
			Metadata: PlanMetadata{Version: FormatVersion},
			Queues: []Queue{{
				ID:      "main",
				Batches: []Batch{{Tasks: []string{"owner/slow:1.0.0"}}},
				Commands: []BuildCommand{{
					ID: "slow", ImageName: "slow", ImageTag: "owner/slow:1.0.0",
					DockerfilePath: "Dockerfile.slow", Steps: []builder.Step{{Args: []string{"sleep", "5"}}},
				}},
			}},
		}

		type outcome struct {
			results []ExecutionResult
			err     error
		}
		done := make(chan outcome, 1)
		go func() {
			results, err := NewExecutor(1, 50*time.Millisecond).Execute(context.Background(), plan)
			done <- outcome{results, err}
		}()

		select {
		case out := <-done:
			if out.err == nil {
				t.Fatalf("run %d: expected an error from the timed-out task", i)
			}
			if len(out.results) != 1 {
				t.Fatalf("run %d: expected 1 result, got %d", i, len(out.results))
			}
			if err := out.results[0].Error; err == nil || !strings.Contains(err.Error(), "timed out after 50ms") {
				t.Fatalf("run %d: expected a timeout error, got %v", i, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("run %d: Execute hung after a task timeout", i)
		}
	}
}

// shellPlan is a one-queue plan of shell commands: each entry is an image
// name, the name of the image it depends on ("" for a root) and its script.
func shellPlan(images ...[3]string) *BuildPlan {
	q := Queue{ID: "main"}
	for _, img := range images {
		cmd := BuildCommand{
			ID: img[0], ImageName: img[0], ImageTag: "owner/" + img[0] + ":1",
			DockerfilePath: "Dockerfile." + img[0], Steps: []builder.Step{{Args: []string{"sh", "-c", img[2]}}},
		}
		if img[1] != "" {
			cmd.DependsOn = "owner/" + img[1] + ":1"
		}
		q.Commands = append(q.Commands, cmd)
	}
	return &BuildPlan{Metadata: PlanMetadata{Version: FormatVersion}, Queues: []Queue{q}}
}

// byImage indexes results by image name.
func byImage(results []ExecutionResult) map[string]ExecutionResult {
	out := map[string]ExecutionResult{}
	for _, r := range results {
		out[r.Command.ImageName] = r
	}
	return out
}

// A failure skips only the failed image's descendants: unrelated images, even
// at the same or a deeper level, are still built.
func TestExecutor_FailureSkipsOnlyDescendants(t *testing.T) {
	p := shellPlan(
		[3]string{"a", "", "exit 1"},
		[3]string{"b", "", "true"},
		[3]string{"a-child", "a", "true"},
		[3]string{"a-grandchild", "a-child", "true"},
		[3]string{"b-child", "b", "true"},
	)
	results, err := NewExecutor(2, 10*time.Second).Execute(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "owner/a:1") {
		t.Fatalf("expected an error naming the failed image, got %v", err)
	}
	if len(results) != 5 {
		t.Fatalf("expected one result per command (5), got %d", len(results))
	}
	r := byImage(results)
	if r["a"].Error == nil || r["a"].Skipped {
		t.Errorf("a: expected a failure, got %+v", r["a"])
	}
	for _, name := range []string{"b", "b-child"} {
		if r[name].Error != nil || r[name].Skipped {
			t.Errorf("%s: expected built, got skipped=%v err=%v", name, r[name].Skipped, r[name].Error)
		}
	}
	for name, parent := range map[string]string{"a-child": "owner/a:1", "a-grandchild": "owner/a-child:1"} {
		if !r[name].Skipped || r[name].Error == nil || !strings.Contains(r[name].Error.Error(), parent) {
			t.Errorf("%s: expected skipped because %s was not built, got skipped=%v err=%v", name, parent, r[name].Skipped, r[name].Error)
		}
	}
	if strings.Contains(err.Error(), "a-child") {
		t.Errorf("skipped images are not failures: %v", err)
	}
}

// A child starts only after its parent finished, but does not wait for
// unrelated images of its parent's level.
func TestExecutor_ChildWaitsForParentOnly(t *testing.T) {
	p := shellPlan(
		[3]string{"slow", "", "sleep 0.6"},
		[3]string{"fast", "", "true"},
		[3]string{"fast-child", "fast", "true"},
	)
	results, err := NewExecutor(4, 10*time.Second).Execute(context.Background(), p)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	r := byImage(results)
	if r["fast-child"].StartTime.Before(r["fast"].EndTime) {
		t.Errorf("fast-child started at %v, before its parent finished at %v", r["fast-child"].StartTime, r["fast"].EndTime)
	}
	if !r["fast-child"].EndTime.Before(r["slow"].EndTime) {
		t.Errorf("fast-child waited for the unrelated slow image (ended %v, slow ended %v)", r["fast-child"].EndTime, r["slow"].EndTime)
	}
}

// No more than workers builds run at the same time.
func TestExecutor_WorkerLimit(t *testing.T) {
	p := shellPlan(
		[3]string{"a", "", "sleep 0.2"},
		[3]string{"b", "", "sleep 0.2"},
		[3]string{"c", "", "sleep 0.2"},
	)
	results, err := NewExecutor(1, 10*time.Second).Execute(context.Background(), p)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for i, x := range results {
		for _, y := range results[i+1:] {
			if x.StartTime.Before(y.EndTime) && y.StartTime.Before(x.EndTime) {
				t.Errorf("%s and %s ran at the same time with 1 worker", x.Command.ImageName, y.Command.ImageName)
			}
		}
	}
}

// A cancelled run still returns a result for every command: the ones that
// never started are skipped with the cancellation as reason.
func TestExecutor_CancelSkipsTheRest(t *testing.T) {
	p := shellPlan(
		[3]string{"a", "", "sleep 5"},
		[3]string{"a-child", "a", "true"},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	results, err := NewExecutor(1, 10*time.Second).Execute(ctx, p)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the context error, got %v", err)
	}
	// The running step is killed with its children (sh -c's sleep), not
	// waited for.
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancelled run took %s: the step's children were not killed", elapsed)
	}
	r := byImage(results)
	if len(r) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if !r["a-child"].Skipped || !errors.Is(r["a-child"].Error, context.DeadlineExceeded) {
		t.Errorf("a-child: expected skipped by the cancellation, got skipped=%v err=%v", r["a-child"].Skipped, r["a-child"].Error)
	}
	if r["a"].Error == nil || strings.Contains(r["a"].Error.Error(), "timed out after") {
		t.Errorf("a: a cancelled build is not a task timeout, got %v", r["a"].Error)
	}
}

// Build output is streamed live, each line prefixed with its image, and also
// kept in the result.
func TestExecutor_StreamsPrefixedOutput(t *testing.T) {
	p := shellPlan([3]string{"a", "", "echo one; echo two >&2; printf partial"})
	var live strings.Builder
	e := NewExecutor(1, 10*time.Second)
	e.Output = &live
	results, err := e.Execute(context.Background(), p)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for _, want := range []string{"[a] one\n", "[a] two\n", "[a] partial\n"} {
		if !strings.Contains(live.String(), want) {
			t.Errorf("live output misses %q:\n%s", want, live.String())
		}
	}
	if got := results[0].Output; got != "one\ntwo\npartial" {
		t.Errorf("result output = %q", got)
	}
}

// An inconsistent plan fails before anything is built.
func TestExecutor_RejectsInconsistentPlans(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	touch := "touch " + marker

	unknown := shellPlan([3]string{"a", "", touch}, [3]string{"b", "missing", touch})
	twice := shellPlan([3]string{"a", "", touch}, [3]string{"a", "", touch})
	cycle := shellPlan([3]string{"a", "b", touch}, [3]string{"b", "a", touch}, [3]string{"c", "", touch})
	for name, tc := range map[string]struct {
		plan *BuildPlan
		want string
	}{
		"unknown dependency": {unknown, "depends on owner/missing:1, which is not in the queue"},
		"planned twice":      {twice, "image owner/a:1 is planned twice"},
		"cycle":              {cycle, "dependency cycle"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewExecutor(2, 10*time.Second).Execute(context.Background(), tc.plan)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error containing %q, got %v", tc.want, err)
			}
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatal("a command ran although the plan is invalid")
			}
		})
	}
}

// A step whose failure is ignored (e.g. removing a list that may not exist)
// doesn't fail the build, and its output is dropped when it fails; a later
// step's failure still fails it.
func TestExecutor_IgnoreErrorSteps(t *testing.T) {
	p := shellPlan([3]string{"a", "", ""}, [3]string{"b", "", ""})
	p.Queues[0].Commands[0].Steps = []builder.Step{
		{Args: []string{"sh", "-c", "echo no such list; exit 1"}, IgnoreError: true},
		{Args: []string{"sh", "-c", "echo removed old list"}, IgnoreError: true},
		{Args: []string{"sh", "-c", "echo built"}},
	}
	p.Queues[0].Commands[1].Steps = []builder.Step{
		{Args: []string{"sh", "-c", "exit 1"}, IgnoreError: true},
		{Args: []string{"sh", "-c", "exit 2"}},
	}
	var live strings.Builder
	e := NewExecutor(1, 10*time.Second)
	e.Output = &live
	results, _ := e.Execute(context.Background(), p)
	r := byImage(results)
	if r["a"].Error != nil || r["a"].Output != "removed old list\nbuilt\n" {
		t.Errorf("a: err=%v output=%q", r["a"].Error, r["a"].Output)
	}
	if strings.Contains(live.String(), "no such list") || !strings.Contains(live.String(), "[a] removed old list") {
		t.Errorf("live output:\n%s", live.String())
	}
	if r["b"].Error == nil || !strings.Contains(r["b"].Error.Error(), "exit status 2") {
		t.Errorf("b: err=%v, want the second step's failure", r["b"].Error)
	}
}

// A conditional parent (OnlyIfMissing) is not built when one of its checks
// succeeds, and counts as built for its children; when none succeeds it is
// built. A grandparent that is available isn't built even if the parent is
// missing.
func TestExecutor_OnlyIfMissing(t *testing.T) {
	dir := t.TempDir()
	built := func(name string) string { return "touch " + filepath.Join(dir, name) }
	wasBuilt := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	p := shellPlan(
		[3]string{"root", "", built("root")},
		[3]string{"root-mid", "root", built("root-mid")},
		[3]string{"root-mid-leaf", "root-mid", built("root-mid-leaf")},
	)
	available := []builder.Step{{Args: []string{"false"}}, {Args: []string{"true"}}} // the registry has it
	missing := []builder.Step{{Args: []string{"false"}}, {Args: []string{"false"}}}
	p.Queues[0].Commands[0].OnlyIfMissing = available
	p.Queues[0].Commands[1].OnlyIfMissing = missing

	results, err := NewExecutor(2, 10*time.Second).Execute(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	r := byImage(results)
	if !r["root"].Available || wasBuilt("root") {
		t.Errorf("root: %+v, built=%v; want available, not built", r["root"], wasBuilt("root"))
	}
	if r["root-mid"].Available || r["root-mid"].Error != nil || !wasBuilt("root-mid") {
		t.Errorf("root-mid: %+v, built=%v; want built (missing)", r["root-mid"], wasBuilt("root-mid"))
	}
	if r["root-mid-leaf"].Error != nil || !wasBuilt("root-mid-leaf") {
		t.Errorf("root-mid-leaf: %+v; want built on its parent", r["root-mid-leaf"])
	}
}

// Conditional parents run on demand, from the bottom up: an available parent
// ends the chain, so its own parent (missing, and whose build would fail) is
// neither checked nor built, and can't keep the changed image from building.
func TestExecutor_OnlyIfMissing_AvailableEndsTheChain(t *testing.T) {
	dir := t.TempDir()
	mark := func(name string) string { return "touch " + filepath.Join(dir, name) }
	ran := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	p := shellPlan(
		[3]string{"root", "", mark("root-built") + "; exit 1"},
		[3]string{"root-mid", "root", mark("root-mid-built")},
		[3]string{"root-mid-leaf", "root-mid", mark("root-mid-leaf-built")},
	)
	p.Queues[0].Commands[0].OnlyIfMissing = []builder.Step{{Args: []string{"sh", "-c", mark("root-checked") + "; exit 1"}}}
	p.Queues[0].Commands[1].OnlyIfMissing = []builder.Step{{Args: []string{"true"}}}

	results, err := NewExecutor(1, 10*time.Second).Execute(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	r := byImage(results)
	if !r["root"].NotNeeded || r["root"].Error != nil || ran("root-checked") || ran("root-built") {
		t.Errorf("root: %+v, checked=%v built=%v; want not needed, untouched", r["root"], ran("root-checked"), ran("root-built"))
	}
	if !r["root-mid"].Available || ran("root-mid-built") {
		t.Errorf("root-mid: %+v; want available, not built", r["root-mid"])
	}
	if r["root-mid-leaf"].Error != nil || !ran("root-mid-leaf-built") {
		t.Errorf("root-mid-leaf: %+v; want built", r["root-mid-leaf"])
	}
}

// A chain of missing conditional parents is built top-down once asked for,
// with a single worker: waiting for a parent or for a child's demand holds no
// worker slot.
func TestExecutor_OnlyIfMissing_MissingChainOneWorker(t *testing.T) {
	p := shellPlan(
		[3]string{"a", "", "true"},
		[3]string{"a-b", "a", "true"},
		[3]string{"a-b-c", "a-b", "true"},
		[3]string{"a-b-c-d", "a-b-c", "true"},
	)
	missing := []builder.Step{{Args: []string{"false"}}}
	for i := 0; i < 3; i++ {
		p.Queues[0].Commands[i].OnlyIfMissing = missing
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	results, err := NewExecutor(1, 10*time.Second).Execute(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	for name, res := range byImage(results) {
		if res.Error != nil || res.Available || res.NotNeeded || res.Skipped {
			t.Errorf("%s: %+v; want built", name, res)
		}
	}
}

// A conditional parent is needed as soon as one child needs it, even when
// another child is available; with no child in the plan it runs as asked.
func TestExecutor_OnlyIfMissing_Demand(t *testing.T) {
	p := shellPlan(
		[3]string{"p", "", "true"},
		[3]string{"p-avail", "p", "exit 1"},
		[3]string{"p-changed", "p", "true"},
		[3]string{"lone", "", "true"},
	)
	missing := []builder.Step{{Args: []string{"false"}}}
	p.Queues[0].Commands[0].OnlyIfMissing = missing
	p.Queues[0].Commands[1].OnlyIfMissing = []builder.Step{{Args: []string{"true"}}}
	p.Queues[0].Commands[3].OnlyIfMissing = missing

	results, err := NewExecutor(2, 10*time.Second).Execute(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	r := byImage(results)
	for _, name := range []string{"p", "p-changed", "lone"} {
		if r[name].Error != nil || r[name].Available || r[name].NotNeeded {
			t.Errorf("%s: %+v; want built", name, r[name])
		}
	}
	if !r["p-avail"].Available {
		t.Errorf("p-avail: %+v; want available", r["p-avail"])
	}
}

// The registry login runs only once the plan is checked: an inconsistent plan
// logs in to nothing.
func TestExecutor_LoginAfterPlanCheck(t *testing.T) {
	p := shellPlan([3]string{"a", "missing", "true"})
	p.Login = []builder.Step{{Args: []string{"sh", "-c", "echo logged in"}}}
	var out bytes.Buffer
	e := NewExecutor(1, time.Minute)
	e.Output = &out
	if _, err := e.Execute(context.Background(), p); err == nil || !strings.Contains(err.Error(), "not in the queue") {
		t.Fatalf("expected the plan to be refused, got %v", err)
	}
	if strings.Contains(out.String(), "logged in") {
		t.Fatalf("logged in before the plan was checked: %q", out.String())
	}
}

// A registry login that hangs fails the run after loginTimeout.
func TestExecutor_LoginTimeout(t *testing.T) {
	old := loginTimeout
	loginTimeout = 200 * time.Millisecond
	t.Cleanup(func() { loginTimeout = old })

	p := shellPlan([3]string{"a", "", "true"})
	p.Login = []builder.Step{{Args: []string{"sleep", "30"}}}
	start := time.Now()
	_, err := NewExecutor(1, time.Minute).Execute(context.Background(), p)
	if err == nil || !strings.Contains(err.Error(), "registry login failed: timed out after") {
		t.Fatalf("expected a login timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the login was not stopped (took %s)", elapsed)
	}
}

// The registry login is the plan's first task: a cancelled run (Ctrl-C) stops
// it like a build, and nothing is built after it.
func TestExecutor_LoginCancelled(t *testing.T) {
	p := shellPlan([3]string{"a", "", "echo built"})
	p.Login = []builder.Step{{Args: []string{"sleep", "30"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	e := NewExecutor(1, time.Minute)
	e.Output = &out
	start := time.Now()
	_, err := e.Execute(ctx, p)
	if err == nil || !strings.Contains(err.Error(), "registry login failed") {
		t.Fatalf("expected the login to be stopped, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("the login was not stopped (took %s)", elapsed)
	}
	if strings.Contains(out.String(), "built") {
		t.Fatalf("built after a cancelled login: %q", out.String())
	}
}

// Every step runs in Executor.Dir (the repository root for a plan with
// repository paths).
func TestExecutor_Dir(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, filepath.Join(dir, "marker"), "")
	e := NewExecutor(1, time.Minute)
	e.Dir = dir
	if _, err := e.Execute(context.Background(), shellPlan([3]string{"a", "", "test -f marker"})); err != nil {
		t.Fatalf("the step did not run in Dir: %v", err)
	}
}
