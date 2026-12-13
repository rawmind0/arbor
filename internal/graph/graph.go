package graph

import (
	"maps"
	"slices"
	"sort"

	"github.com/rawmind0/arbor/internal/config"
)

// Node is one image (all of its architectures).
type Node struct {
	Image        *config.ImageConfig
	ImageTag     string  // [url/][owner/]name:version (the manifest tag for multi-arch)
	Dependencies []*Node // the parent image, if any (at most one)
	Dependents   []*Node // the child images, in name order
	Level        int     // depth in the hierarchy: 0 for a root
	Changed      bool
}

// Graph is the dependency graph of one source's images (sources are
// independent hierarchies, each planned as its own queue). The images form a
// tree (each child has exactly one parent, as nested in the config), so an
// image's level is its depth and there are no cycles.
type Graph struct {
	Nodes  []*Node   // parents before children, siblings in name order
	Levels [][]*Node // nodes by depth, each level in name order
	config *config.Config
	source string
}

// NewGraph returns the graph of the images of cfg's source sourceID (see
// config.SourceIDs); call Build to populate it. An unknown source has no images.
func NewGraph(cfg *config.Config, sourceID string) *Graph {
	return &Graph{config: cfg, source: sourceID}
}

// Build creates one node per image of the source. The order is fully
// determined by the config, so the same config always gives the same plan.
func (g *Graph) Build() {
	g.Nodes, g.Levels = nil, nil
	if source := g.config.Sources[g.source]; source != nil {
		g.add(source.Images, nil)
	}
	for _, level := range g.Levels {
		sort.Slice(level, func(i, j int) bool { return level[i].Image.Name < level[j].Image.Name })
	}
}

// add creates the nodes of an image tree whose parent node is parent (nil for
// the roots).
func (g *Graph) add(images map[string]*config.ImageConfig, parent *Node) {
	for _, key := range slices.Sorted(maps.Keys(images)) {
		img := images[key]
		node := &Node{
			Image:    img,
			ImageTag: g.config.Config.Registry.Tag(img.Name, img.Version),
			Changed:  img.Changed,
		}
		if parent != nil {
			node.Level = parent.Level + 1
			node.Dependencies = []*Node{parent}
			parent.Dependents = append(parent.Dependents, node)
		}
		g.Nodes = append(g.Nodes, node)
		if node.Level == len(g.Levels) {
			g.Levels = append(g.Levels, nil)
		}
		g.Levels[node.Level] = append(g.Levels[node.Level], node)
		g.add(img.Images, node)
	}
}

// GetBuildOrder returns every node level by level (parents before children).
func (g *Graph) GetBuildOrder() []*Node {
	var order []*Node
	for _, level := range g.Levels {
		order = append(order, level...)
	}
	return order
}

// GetChangedNodes returns the nodes whose image is marked as changed.
func (g *Graph) GetChangedNodes() []*Node {
	var changed []*Node
	for _, node := range g.Nodes {
		if node.Changed {
			changed = append(changed, node)
		}
	}
	return changed
}

// GetAffectedNodes returns changedNodes plus everything below them, by level
// and then name (the order a full build uses).
func (g *Graph) GetAffectedNodes(changedNodes []*Node) []*Node {
	affected := map[*Node]bool{}
	var add func(*Node)
	add = func(node *Node) {
		if affected[node] {
			return
		}
		affected[node] = true
		for _, child := range node.Dependents {
			add(child)
		}
	}
	for _, node := range changedNodes {
		add(node)
	}

	var result []*Node
	for _, node := range g.GetBuildOrder() {
		if affected[node] {
			result = append(result, node)
		}
	}
	return result
}

// GetNeededParents returns the ancestors of nodes that are not among them:
// the parents their builds need FROM, and those parents' own parents, up to
// the roots. They come in build order (by level, then name).
func (g *Graph) GetNeededParents(nodes []*Node) []*Node {
	planned := make(map[*Node]bool, len(nodes))
	for _, node := range nodes {
		planned[node] = true
	}
	needed := map[*Node]bool{}
	for _, node := range nodes {
		for p := parentOf(node); p != nil && !planned[p] && !needed[p]; p = parentOf(p) {
			needed[p] = true
		}
	}
	var result []*Node
	for _, node := range g.GetBuildOrder() {
		if needed[node] {
			result = append(result, node)
		}
	}
	return result
}

// parentOf returns node's parent node, nil for a root.
func parentOf(node *Node) *Node {
	if len(node.Dependencies) == 0 {
		return nil
	}
	return node.Dependencies[0]
}

// GetParentImageTag returns the image node builds FROM (its BASE): its
// parent's tag, or for a root its base_image ("" when it has none).
func (g *Graph) GetParentImageTag(node *Node) string {
	if len(node.Dependencies) == 0 {
		return node.Image.BaseImage
	}
	return node.Dependencies[0].ImageTag
}
