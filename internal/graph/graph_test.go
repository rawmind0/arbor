package graph

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/rawmind0/arbor/internal/config"
	"github.com/rawmind0/arbor/test/examples"
)

// The graph is built per source, as the plan does: from one source's images.

// sourceGraph builds the graph of one source of a loaded config.
func sourceGraph(t *testing.T, cfg *config.Config, source string) *Graph {
	t.Helper()
	g := NewGraph(cfg, source)
	g.Build()
	return g
}

// node returns the graph's node of the named image.
func node(t *testing.T, g *Graph, name string) *Node {
	t.Helper()
	for _, n := range g.Nodes {
		if n.Image.Name == name {
			return n
		}
	}
	t.Fatalf("no node %q", name)
	return nil
}

func names(nodes []*Node) []string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.Image.Name)
	}
	sort.Strings(out)
	return out
}

func levels(g *Graph) [][]string {
	var out [][]string
	for _, l := range g.Levels {
		out = append(out, names(l))
	}
	return out
}

// The hierarchy example: three levels, each image depending on its parent; its
// two roots (ubuntu, tools) start the first level.
func TestBuild_Hierarchy(t *testing.T) {
	g := sourceGraph(t, examples.Load(t, "hierarchy"), "main")

	want := [][]string{
		{"tools", "ubuntu"},
		{"ubuntu_api", "ubuntu_golang", "ubuntu_nodejs", "ubuntu_nodejs22"},
		{"ubuntu_golang_worker", "ubuntu_nodejs_backend", "ubuntu_nodejs_frontend"},
	}
	if got := levels(g); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("levels = %v, want %v", got, want)
	}
	deps := map[string][]string{
		"ubuntu": nil, "tools": nil,
		"ubuntu_nodejs": {"ubuntu"}, "ubuntu_nodejs22": {"ubuntu"}, "ubuntu_golang": {"ubuntu"}, "ubuntu_api": {"ubuntu"},
		"ubuntu_nodejs_frontend": {"ubuntu_nodejs"}, "ubuntu_nodejs_backend": {"ubuntu_nodejs"},
		"ubuntu_golang_worker": {"ubuntu_golang"},
	}
	for _, n := range g.Nodes {
		if got := names(n.Dependencies); !slices.Equal(got, deps[n.Image.Name]) {
			t.Errorf("%s depends on %v, want %v", n.Image.Name, got, deps[n.Image.Name])
		}
	}
	if got := names(node(t, g, "ubuntu_nodejs").Dependents); !slices.Equal(got, []string{"ubuntu_nodejs_backend", "ubuntu_nodejs_frontend"}) {
		t.Errorf("ubuntu_nodejs dependents = %v", got)
	}
	for _, n := range g.Nodes {
		if n.Level != len(strings.Split(n.Image.Name, config.NameSeparator))-1 {
			t.Errorf("%s level = %d, want its depth", n.Image.Name, n.Level)
		}
	}

	// Build order is level by level.
	order := g.GetBuildOrder()
	for i := 1; i < len(order); i++ {
		if order[i].Level < order[i-1].Level {
			t.Errorf("build order not by level: %v", names(order))
		}
	}
}

// Tags are the canonical [url/]owner/name:version; a root's parent is its
// base_image, a child's its parent's tag.
func TestTagsAndParents(t *testing.T) {
	g := sourceGraph(t, examples.Load(t, "multiarch"), "main")
	want := map[string][2]string{ // name -> {tag, parent tag}
		"ubuntu":                 {"registry.example.com/myorg/ubuntu:22.04.2", "ubuntu:22.04"},
		"ubuntu_golang":          {"registry.example.com/myorg/ubuntu_golang:1.23.7", "registry.example.com/myorg/ubuntu:22.04.2"},
		"ubuntu_golang_app":      {"registry.example.com/myorg/ubuntu_golang_app:1.0.2", "registry.example.com/myorg/ubuntu_golang:1.23.7"},
		"ubuntu_agent":           {"registry.example.com/myorg/ubuntu_agent:1.0.1", "registry.example.com/myorg/ubuntu:22.04.2"},
		"ubuntu_agent_agent-app": {"registry.example.com/myorg/ubuntu_agent_agent-app:1.0.1", "registry.example.com/myorg/ubuntu_agent:1.0.1"},
	}
	for _, n := range g.Nodes {
		w := want[n.Image.Name]
		if n.ImageTag != w[0] {
			t.Errorf("%s tag = %q, want %q", n.Image.Name, n.ImageTag, w[0])
		}
		if got := g.GetParentImageTag(n); got != w[1] {
			t.Errorf("%s parent = %q, want %q", n.Image.Name, got, w[1])
		}
	}
}

// A root without base_image (the hierarchy's tools) has no parent to inject.
func TestParentOfRootWithoutBaseImage(t *testing.T) {
	g := sourceGraph(t, examples.Load(t, "hierarchy"), "main")
	if got := g.GetParentImageTag(node(t, g, "tools")); got != "" {
		t.Errorf("parent = %q, want none", got)
	}
}

// Changed images plus everything below them, sorted by level.
func TestAffectedNodes(t *testing.T) {
	cfg := examples.Load(t, "hierarchy")
	cfg.Sources["main"].Images["ubuntu"].Images["nodejs"].Changed = true
	g := sourceGraph(t, cfg, "main")

	changed := g.GetChangedNodes()
	if got := names(changed); !slices.Equal(got, []string{"ubuntu_nodejs"}) {
		t.Fatalf("changed = %v, want [ubuntu_nodejs]", got)
	}
	affected := g.GetAffectedNodes(changed)
	var order []string
	for _, n := range affected {
		order = append(order, n.Image.Name)
	}
	if want := []string{"ubuntu_nodejs", "ubuntu_nodejs_backend", "ubuntu_nodejs_frontend"}; !slices.Equal(order, want) {
		t.Errorf("affected = %v, want %v (by level, then name)", order, want)
	}
}

// Several roots and leaves in one source.
func TestMultipleRoots(t *testing.T) {
	cfg := examples.Files(t, map[string]string{
		"config.yaml": "config:\n  registry:\n    owner: test\nimages:\n" +
			"  a:\n    version: 1.0.0\n    base_image: alpine:3.18\n" +
			"    images:\n      a1:\n        version: 1.0.0\n      a2:\n        version: 1.0.0\n" +
			"  b:\n    version: 1.0.0\n    base_image: alpine:3.18\n",
	})
	g := sourceGraph(t, cfg, "main")
	want := [][]string{{"a", "b"}, {"a_a1", "a_a2"}}
	if got := levels(g); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("levels = %v, want %v", got, want)
	}
}

// A config without images (no sources) has nothing to build.
func TestBuild_Empty(t *testing.T) {
	cfg := examples.Files(t, map[string]string{"config.yaml": "config:\n  registry:\n    owner: test\n  builder: docker\n"})
	g := NewGraph(cfg, config.MainSource)
	g.Build()
	if len(g.Nodes) != 0 || len(g.Levels) != 0 {
		t.Errorf("empty graph: nodes=%d levels=%d", len(g.Nodes), len(g.Levels))
	}
}

// The same config always gives the same graph: nodes and levels in name
// order, never in map order.
func TestBuild_Deterministic(t *testing.T) {
	cfg := examples.Load(t, "hierarchy")
	first := sourceGraph(t, cfg, "main")
	for i := 0; i < 20; i++ {
		g := sourceGraph(t, cfg, "main")
		for j := range first.Nodes {
			if g.Nodes[j].Image.Name != first.Nodes[j].Image.Name {
				t.Fatalf("run %d: node %d = %s, first run had %s", i, j, g.Nodes[j].Image.Name, first.Nodes[j].Image.Name)
			}
		}
		for l := range first.Levels {
			for j := range first.Levels[l] {
				if g.Levels[l][j].Image.Name != first.Levels[l][j].Image.Name {
					t.Fatalf("run %d: level %d differs", i, l)
				}
			}
		}
	}
}

// The parents a set of images needs FROM: every unplanned ancestor, up to the
// root, in build order; none when the parent is in the set.
func TestGetNeededParents(t *testing.T) {
	g := sourceGraph(t, examples.Load(t, "hierarchy"), "main")
	frontend := node(t, g, "ubuntu_nodejs_frontend")
	if got := names(g.GetNeededParents([]*Node{frontend})); !slices.Equal(got, []string{"ubuntu", "ubuntu_nodejs"}) {
		t.Errorf("needed parents of the frontend = %v, want ubuntu and ubuntu_nodejs", got)
	}
	nodejs := node(t, g, "ubuntu_nodejs")
	if got := names(g.GetNeededParents([]*Node{nodejs, frontend, node(t, g, "ubuntu_nodejs_backend")})); !slices.Equal(got, []string{"ubuntu"}) {
		t.Errorf("needed parents of nodejs and its children = %v, want ubuntu", got)
	}
	if got := g.GetNeededParents([]*Node{node(t, g, "ubuntu"), node(t, g, "tools")}); len(got) != 0 {
		t.Errorf("roots need no parent, got %v", names(got))
	}
	order := g.GetNeededParents([]*Node{node(t, g, "ubuntu_golang_worker"), frontend})
	if order[0].Image.Name != "ubuntu" {
		t.Errorf("needed parents not in build order: %v", names(order))
	}
}
