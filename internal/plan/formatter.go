package plan

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rawmind0/arbor/internal/builder"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

// formatTemplates renders the text output formats (human, commands, graph). The
// structured formats (json, yaml) use encoders instead — they are serialization,
// not text rendering.
var formatTemplates = template.Must(template.New("plan").Funcs(template.FuncMap{
	"join":    strings.Join,
	"step":    stepLine,
	"checks":  checksLine,
	"add":     func(a, b int) int { return a + b },
	"rfc3339": func(t time.Time) string { return t.Format(time.RFC3339) },
	// commandFor finds a queue's build command by image tag (batches list tags).
	"commandFor": func(q Queue, tag string) *BuildCommand {
		if i := commandIndex(q, tag); i >= 0 {
			return &q.Commands[i]
		}
		return nil
	},
	"needFn":     needFn,
	"parentNeed": parentNeed,
	"builds":     builds,
}).ParseFS(templateFS, "templates/*.tmpl"))

// commandIndex returns the index of the queue's command building tag, or -1.
func commandIndex(q Queue, tag string) int {
	for i := range q.Commands {
		if q.Commands[i].ImageTag == tag {
			return i
		}
	}
	return -1
}

// builds returns the commands of a batch the commands script runs in order:
// all but the conditional ones, which run when an image built on them calls
// their needFn.
func builds(q Queue, b Batch) []*BuildCommand {
	var out []*BuildCommand
	for _, tag := range b.Tasks {
		if i := commandIndex(q, tag); i >= 0 && len(q.Commands[i].OnlyIfMissing) == 0 {
			out = append(out, &q.Commands[i])
		}
	}
	return out
}

// needFn names the commands script's shell function for the conditional
// command ci of queue qi (see BuildCommand.OnlyIfMissing): it checks the image
// and builds it (after its own parent, when that one is conditional too) only
// when an image built on it calls it, once.
func needFn(qi, ci int) string {
	return fmt.Sprintf("need_q%d_c%d", qi, ci)
}

// parentNeed returns the needFn of the command's parent when that parent is
// conditional ("" otherwise): what the commands script calls before building
// the command.
func parentNeed(qi int, q Queue, c *BuildCommand) string {
	if c.DependsOn == "" {
		return ""
	}
	if pi := commandIndex(q, c.DependsOn); pi >= 0 && len(q.Commands[pi].OnlyIfMissing) > 0 {
		return needFn(qi, pi)
	}
	return ""
}

// stepLine renders a step as a shell line; a failure of an IgnoreError step is
// expected, so the line tolerates it (and drops its output).
func stepLine(step builder.Step) string {
	if step.IgnoreError {
		return builder.ShellJoin(step.Args) + " >/dev/null 2>&1 || true"
	}
	return builder.ShellJoin(step.Args)
}

// checksLine renders availability checks as one shell condition that holds
// when one of them succeeds (their output dropped).
func checksLine(checks []builder.Step) string {
	parts := make([]string, len(checks))
	for i, c := range checks {
		parts[i] = builder.ShellJoin(c.Args) + " >/dev/null 2>&1"
	}
	return strings.Join(parts, " || ")
}

// Formatter renders a build plan to a writer in a chosen format.
type Formatter struct {
	plan   *BuildPlan
	writer io.Writer
}

// NewFormatter creates a new formatter.
func NewFormatter(plan *BuildPlan, writer io.Writer) *Formatter {
	return &Formatter{plan: plan, writer: writer}
}

// Format renders the plan in the given format.
func (f *Formatter) Format(format string) error {
	switch format {
	case "human", "text", "":
		return f.formatHuman()
	case "commands":
		return f.formatCommands()
	case "graph":
		return f.formatGraph()
	case "json":
		return f.formatJSON()
	case "yaml", "yml":
		return f.formatYAML()
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

func (f *Formatter) formatHuman() error    { return f.render("human.tmpl") }
func (f *Formatter) formatCommands() error { return f.render("commands.tmpl") }
func (f *Formatter) formatGraph() error    { return f.render("graph.tmpl") }

// render executes the named template against the plan, writing to the output.
func (f *Formatter) render(name string) error {
	return formatTemplates.ExecuteTemplate(f.writer, name, f.plan)
}

// formatJSON outputs the plan as indented JSON.
func (f *Formatter) formatJSON() error {
	encoder := json.NewEncoder(f.writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(f.plan)
}

// formatYAML outputs the plan as YAML.
func (f *Formatter) formatYAML() error {
	encoder := yaml.NewEncoder(f.writer)
	if err := encoder.Encode(f.plan); err != nil {
		_ = encoder.Close()
		return err
	}
	return encoder.Close()
}
