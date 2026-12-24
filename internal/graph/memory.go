// Package graph implements the in-memory knowledge-graph layer for the
// AxiomEngine. It stores curriculum prerequisite relationships as directed
// GraphTuple triples and provides algorithms for subgraph extraction (BFS),
// topological prerequisite ordering (DFS), and cognitive shadow graph
// generation for teacher-dashboard visualization.
//
// The graph is immutable after construction and safe for concurrent reads.
package graph

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// bfsEntry is an internal queue element used by the breadth-first subgraph
// extraction algorithm. It pairs a node name with the current traversal depth
// to enforce depth-limited exploration.
type bfsEntry struct {
	node  string
	depth int
}

// InMemoryGraph is a bidirectional adjacency-list representation of a
// curriculum knowledge graph. It maintains these indexes:
//   - forward: subject -> []GraphTuple (outgoing edges)
//   - reverse: object  -> []GraphTuple (incoming edges)
//   - nodes:   set of all unique node names
//   - canonical: normalized names -> stored node names
//   - loose:   second keys -> all stored node names that have them
//   - links:   stored node name -> approved links
type InMemoryGraph struct {
	forward   map[string][]domain.GraphTuple // subject → tuples
	reverse   map[string][]domain.GraphTuple // object  → tuples
	nodes     map[string]bool                // all unique node names
	canonical map[string]string
	loose     map[string][]string
	all       []domain.GraphTuple
	links     map[string][]domain.Resource

	explanations map[string]string
}

// NewInMemoryGraph returns the embedded curriculum graph.
func NewInMemoryGraph() *InMemoryGraph {
	g, err := Decode(bytes.NewReader(seed))
	if err != nil {
		panic(err)
	}
	return g
}

// add indexes a validated tuple during construction. The caller discards the
// candidate graph if either node fails registration.
func (g *InMemoryGraph) add(t domain.GraphTuple) error {
	for _, name := range [...]string{t.Subject, t.Object} {
		if g.nodes[name] {
			continue
		}
		key := Canonical(name)
		if previous, exists := g.canonical[key]; exists {
			return fmt.Errorf("has canonical node name collision: %q and %q", previous, name)
		}
		if len(g.nodes) == maxGraphNodes {
			return fmt.Errorf("would exceed the graph limit of %d distinct nodes", maxGraphNodes)
		}
		g.nodes[name] = true
		g.canonical[key] = name
		second := looseKey(key)
		g.loose[second] = append(g.loose[second], name)
	}
	g.forward[t.Subject] = append(g.forward[t.Subject], t)
	g.reverse[t.Object] = append(g.reverse[t.Object], t)
	g.all = append(g.all, t)
	return nil
}

// All returns a defensive copy of every GraphTuple in the graph.
// The returned slice is safe to mutate without affecting the graph.
func (g *InMemoryGraph) All() []domain.GraphTuple {
	out := make([]domain.GraphTuple, len(g.all))
	copy(out, g.all)
	return out
}

// NodeExists returns true if the given name appears as either a Subject
// or Object in any tuple. This is an O(1) lookup against the internal
// node set and is used by the hallucination-guard validation stage.
func (g *InMemoryGraph) NodeExists(name string) bool {
	return g.nodes[name]
}

// Resolve returns the stored node name for a canonical topic match. Without one,
// it returns the only node that has the same name in another character width or
// with the digits of another script.
func (g *InMemoryGraph) Resolve(name string) (string, bool) {
	return g.ResolveAmong(name, nil)
}

// ResolveAmong is Resolve for a name that probably means one of the expected
// nodes. They decide if several nodes differ only in width or digits.
func (g *InMemoryGraph) ResolveAmong(name string, expected []string) (string, bool) {
	key := Canonical(name)
	if node, ok := g.canonical[key]; ok {
		return node, true
	}
	if !hasSecondKey(name) {
		return "", false
	}
	nodes := g.loose[looseKey(key)]
	if len(nodes) > 1 {
		nodes = slices.DeleteFunc(slices.Clone(nodes), func(node string) bool { return !slices.Contains(expected, node) })
	}
	if len(nodes) != 1 {
		return "", false
	}
	return nodes[0], true
}

// GetPrerequisiteChain performs a depth-first post-order traversal of the
// forward adjacency list starting from the given topic, following only
// "depends_on" and "is_a" edges. It returns the prerequisite nodes in
// topological order (deepest prerequisite first, immediate prerequisite last).
// The topic itself is excluded from the returned slice.
//
// If the topic does not exist in the graph or has no outgoing prerequisite
// edges, an empty slice is returned. Cyclic graphs are rejected at load time.
func (g *InMemoryGraph) GetPrerequisiteChain(topic string) []string {
	chain, _ := g.prerequisiteChain(topic, nil)
	return chain
}

// PrerequisiteChainContext returns the stored topic's prerequisite order until canceled.
func (g *InMemoryGraph) PrerequisiteChainContext(ctx context.Context, topic string) ([]string, error) {
	return g.prerequisiteChain(topic, ctx.Err)
}

func (g *InMemoryGraph) prerequisiteChain(topic string, checkCanceled func() error) ([]string, error) {
	walk := prerequisiteWalk{state: make(map[string]visitState)}
	chain := []string{}
	_, err := walk.visitWithCancel(g, topic, func(node string) {
		if node != topic {
			chain = append(chain, node)
		}
	}, checkCanceled)
	if err != nil {
		return nil, err
	}
	return chain, nil
}

// GetLocalSubgraph performs a depth-limited breadth-first traversal starting
// from each topic in failedTopics. It walks both forward (subject->object)
// and reverse (object->subject) edges, collecting all unique tuples reachable
// within the specified depth. This bidirectional traversal ensures that both
// prerequisites and dependent concepts are captured in the returned subgraph.
func (g *InMemoryGraph) GetLocalSubgraph(failedTopics []string, depth int) []domain.GraphTuple {
	tuples, _ := g.localSubgraph(failedTopics, depth, func() error { return nil })
	return tuples
}

// LocalSubgraphContext collects the same tuples as GetLocalSubgraph until canceled.
func (g *InMemoryGraph) LocalSubgraphContext(ctx context.Context, failedTopics []string, depth int) ([]domain.GraphTuple, error) {
	return g.localSubgraph(failedTopics, depth, ctx.Err)
}

func (g *InMemoryGraph) localSubgraph(failedTopics []string, depth int, canceled func() error) ([]domain.GraphTuple, error) {
	if err := canceled(); err != nil {
		return nil, err
	}
	if depth < 0 {
		return []domain.GraphTuple{}, nil
	}
	estimatedNodes := len(failedTopics) * (depth + 1) * 4
	visited := make(map[string]bool, estimatedNodes)
	seen := make(map[domain.GraphTuple]bool, estimatedNodes)
	result := make([]domain.GraphTuple, 0, estimatedNodes)

	queue := make([]bfsEntry, 0, estimatedNodes)
	for _, topic := range failedTopics {
		if err := canceled(); err != nil {
			return nil, err
		}
		queue = append(queue, bfsEntry{node: topic, depth: 0})
		visited[topic] = true
	}

	head := 0
	for head < len(queue) {
		if err := canceled(); err != nil {
			return nil, err
		}
		cur := queue[head]
		head++

		// Follow the edges in both directions. The node itself is already visited.
		for _, tuples := range [...][]domain.GraphTuple{g.forward[cur.node], g.reverse[cur.node]} {
			for _, t := range tuples {
				if err := canceled(); err != nil {
					return nil, err
				}
				if !seen[t] {
					seen[t] = true
					result = append(result, t)
				}
				for _, neighbor := range [...]string{t.Subject, t.Object} {
					if cur.depth < depth && !visited[neighbor] {
						visited[neighbor] = true
						queue = append(queue, bfsEntry{node: neighbor, depth: cur.depth + 1})
					}
				}
			}
		}
	}

	return result, nil
}

// GenerateCognitiveShadow constructs a filtered Cognitive Shadow Graph for
// frontend visualization (Cytoscape.js / D3.js). Given a target topic, it
// extracts a depth-1 local subgraph around each seed topic, classifies
// every node using failure and prerequisite evidence, and prunes orphan nodes
// (nodes with no edges in the filtered subgraph).
//
// Cognitive state classification:
//   - "failed":   the node name appears in the failedTopics input.
//   - "learning": the node is a transitive prerequisite of at least one
//     failed topic (determined via GetPrerequisiteChain) but is not itself
//     in the failed set.
//   - "mastered": the node name appears in the mastered topics, which also
//     override "learning".
//   - "unassessed": all remaining nodes. Nothing is known about them, with or
//     without a list of mastered topics.
//
// The targetTopic parameter selects which failed topic's local neighborhood
// to visualize. If targetTopic is empty, all failedTopics are used as BFS
// seeds. The subgraph covers depth 1: it contains every edge of a seed and
// every edge of its direct neighbors, so nodes two steps from a seed appear
// as the far end of those edges.
func (g *InMemoryGraph) GenerateCognitiveShadow(failedTopics []string, targetTopic string, masteredTopics ...[]string) domain.CognitiveGraphResponse {
	graph, _ := g.GenerateCognitiveShadowContext(context.Background(), failedTopics, targetTopic, masteredTopics...)
	return graph
}

// GenerateCognitiveShadowContext builds the visualization until canceled.
func (g *InMemoryGraph) GenerateCognitiveShadowContext(ctx context.Context, failedTopics []string, targetTopic string, masteredTopics ...[]string) (domain.CognitiveGraphResponse, error) {
	if err := ctx.Err(); err != nil {
		return domain.CognitiveGraphResponse{}, err
	}
	masteredSet := make(map[string]bool)
	for _, topics := range masteredTopics {
		for _, topic := range topics {
			if err := ctx.Err(); err != nil {
				return domain.CognitiveGraphResponse{}, err
			}
			masteredSet[topic] = true
		}
	}
	failedSet := make(map[string]bool, len(failedTopics))
	for _, t := range failedTopics {
		if err := ctx.Err(); err != nil {
			return domain.CognitiveGraphResponse{}, err
		}
		failedSet[t] = true
	}

	// Collect all prerequisite nodes of failed topics → "learning"
	learningSet := make(map[string]bool, len(failedTopics)*4)
	for _, topic := range failedTopics {
		chain, err := g.prerequisiteChain(topic, ctx.Err)
		if err != nil {
			return domain.CognitiveGraphResponse{}, err
		}
		for _, prereq := range chain {
			if err := ctx.Err(); err != nil {
				return domain.CognitiveGraphResponse{}, err
			}
			if !failedSet[prereq] {
				learningSet[prereq] = true
			}
		}
	}

	// If a target topic is specified, use only that topic as the seed.
	// Otherwise, use all failed topics.
	seeds := failedTopics
	if targetTopic != "" {
		seeds = []string{targetTopic}
	}

	subgraphTuples, err := g.localSubgraph(seeds, 1, ctx.Err)
	if err != nil {
		return domain.CognitiveGraphResponse{}, err
	}

	// Build edges from the filtered subgraph tuples
	edges := make([]domain.VisualEdge, 0, len(subgraphTuples))
	connectedNodes := make(map[string]bool, len(subgraphTuples)*2)
	for _, t := range subgraphTuples {
		if err := ctx.Err(); err != nil {
			return domain.CognitiveGraphResponse{}, err
		}
		edges = append(edges, domain.VisualEdge{
			Source:   t.Subject,
			Target:   t.Object,
			Relation: t.Relation,
		})
		connectedNodes[t.Subject] = true
		connectedNodes[t.Object] = true
	}

	// Build nodes ONLY for nodes that appear in at least one edge
	nodes := make([]domain.VisualNode, 0, len(connectedNodes))
	for name := range connectedNodes {
		if err := ctx.Err(); err != nil {
			return domain.CognitiveGraphResponse{}, err
		}
		state := "unassessed"
		switch {
		case failedSet[name]:
			state = "failed"
		case masteredSet[name]:
			state = "mastered"
		case learningSet[name]:
			state = "learning"
		}
		nodes = append(nodes, domain.VisualNode{
			ID:             name,
			Label:          name,
			CognitiveState: state,
		})
	}

	slices.SortFunc(nodes, func(a, b domain.VisualNode) int { return cmp.Compare(a.ID, b.ID) })
	if err := ctx.Err(); err != nil {
		return domain.CognitiveGraphResponse{}, err
	}
	slices.SortFunc(edges, func(a, b domain.VisualEdge) int {
		if n := cmp.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if n := cmp.Compare(a.Target, b.Target); n != 0 {
			return n
		}
		return cmp.Compare(a.Relation, b.Relation)
	})
	if err := ctx.Err(); err != nil {
		return domain.CognitiveGraphResponse{}, err
	}
	return domain.CognitiveGraphResponse{
		Nodes: nodes,
		Edges: edges,
	}, nil
}
