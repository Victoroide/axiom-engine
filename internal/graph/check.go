package graph

import (
	"context"
	"math/bits"
	"slices"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// TopicCheckContext names the one topic to test a learner on next, to find the
// prerequisite that is missing below the failed topics, or the failed topic to
// start with once nothing is left to check. The names are stored names, already
// resolved, and at least one topic is failed.
//
// Known are the mastered topics and everything they transitively require. Unlike
// the other searches, this one takes a mastered topic as proof of its
// prerequisites, but only if none of them is failed: otherwise the learner passed
// it without knowing all it requires. A failed topic is never known.
//
// The search looks at the failed topic with the fewest prerequisites that are
// not known, then at the first by name. A failed topic is not known, so it comes
// before every failed topic that requires it, and none of the open topics, the
// prerequisites that are not known, is itself failed. Of N open topics, a passed
// check settles the topic and its k-1 open prerequisites, and a failed one
// leaves only these k-1. The topic to check has the largest min(k, N-k+1), then
// the first name.
//
// The memory grows with the topics and relations that the failed and mastered
// topics require. The search stops when ctx ends.
func (g *InMemoryGraph) TopicCheckContext(ctx context.Context, failed, mastered []string) (domain.TopicCheckResponse, error) {
	if err := ctx.Err(); err != nil {
		return domain.TopicCheckResponse{}, err
	}
	known, err := g.knownTopics(ctx, failed, mastered)
	if err != nil {
		return domain.TopicCheckResponse{}, err
	}

	// names has the failed topics and all they require, each after its
	// prerequisites. From here on a topic is its place in names.
	names, err := g.withPrerequisites(ctx, failed)
	if err != nil {
		return domain.TopicCheckResponse{}, err
	}
	place := make(map[string]int, len(names))
	direct := make([][]int, len(names))
	var unknown []int
	knownTopics := []string{}
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return domain.TopicCheckResponse{}, err
		}
		place[name] = i
		direct[i] = make([]int, 0, len(g.forward[name]))
		for _, edge := range g.forward[name] {
			direct[i] = append(direct[i], place[edge.Object])
		}
		if known[name] {
			knownTopics = append(knownTopics, name)
		} else {
			unknown = append(unknown, i)
		}
	}
	slices.Sort(knownTopics)
	counts, err := countUnknown(ctx, direct, unknown)
	if err != nil {
		return domain.TopicCheckResponse{}, err
	}
	lowest := -1
	for _, name := range failed {
		i := place[name]
		if lowest < 0 || counts[i] < counts[lowest] || (counts[i] == counts[lowest] && name < names[lowest]) {
			lowest = i
		}
	}
	response := domain.TopicCheckResponse{OpenCount: counts[lowest] - 1, KnownTopics: knownTopics}
	if response.OpenCount == 0 {
		start, err := g.topic(ctx, names[lowest])
		response.StartWith = &start
		return response, err
	}
	check, err := g.topic(ctx, names[bestSplit(names, direct, unknown, counts, lowest)])
	response.Check = &check
	return response, err
}

// knownTopics returns the mastered topics and all prerequisites of those that do
// not require a failed topic, without the failed topics.
func (g *InMemoryGraph) knownTopics(ctx context.Context, failed, mastered []string) (map[string]bool, error) {
	names, err := g.withPrerequisites(ctx, mastered)
	if err != nil {
		return nil, err
	}
	// refuted has the failed topics and those that require one. Each topic comes
	// after its prerequisites, so one pass is enough.
	refuted := make(map[string]bool, len(failed))
	for _, name := range failed {
		refuted[name] = true
	}
	for _, name := range names {
		if slices.ContainsFunc(g.forward[name], func(edge domain.GraphTuple) bool { return refuted[edge.Object] }) {
			refuted[name] = true
		}
	}
	proof := slices.DeleteFunc(slices.Clone(mastered), func(name string) bool { return refuted[name] })
	proven, err := g.withPrerequisites(ctx, proof)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(names))
	for _, name := range slices.Concat(mastered, proven) {
		known[name] = true
	}
	for _, name := range failed {
		delete(known, name)
	}
	return known, nil
}

// bestSplit returns the open topic below lowest that leaves the fewest open
// topics whatever the answer is. All unknown topics that lowest requires are open.
func bestSplit(names []string, direct [][]int, unknown []int, counts []int, lowest int) int {
	required := make([]bool, lowest+1)
	required[lowest] = true
	for i := lowest; i >= 0; i-- {
		if required[i] {
			for _, prerequisite := range direct[i] {
				required[prerequisite] = true
			}
		}
	}
	open := counts[lowest] - 1
	best, bestSize := -1, 0
	for _, i := range unknown {
		if i >= lowest {
			break
		}
		if !required[i] {
			continue
		}
		// All unknown topics that an open topic requires are open too.
		size := min(counts[i], open-counts[i]+1)
		if size > bestSize || (size == bestSize && names[i] < names[best]) {
			best, bestSize = i, size
		}
	}
	return best
}

// withPrerequisites returns the topics and everything they transitively require,
// each once and after its own prerequisites.
func (g *InMemoryGraph) withPrerequisites(ctx context.Context, topics []string) ([]string, error) {
	var names []string
	walk := prerequisiteWalk{state: make(map[string]visitState)}
	for _, topic := range topics {
		if _, err := walk.visitWithCancel(g, topic, func(name string) { names = append(names, name) }, ctx.Err); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// countUnknown returns for each topic how many of the unknown topics are the
// topic itself or one of its transitive prerequisites. direct holds the direct
// prerequisites of each topic, which all have a lower place.
//
// A set for each topic would need memory in proportion to the square of their
// number. Instead, each pass follows 64 unknown topics, one bit for each.
func countUnknown(ctx context.Context, direct [][]int, unknown []int) ([]int, error) {
	counts := make([]int, len(direct))
	masks := make([]uint64, len(direct))
	for block := range slices.Chunk(unknown, 64) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clear(masks)
		for bit, i := range block {
			masks[i] = 1 << bit
		}
		// No topic before the first one of the block can require one of them.
		for i := block[0]; i < len(direct); i++ {
			mask := masks[i]
			for _, prerequisite := range direct[i] {
				mask |= masks[prerequisite]
			}
			masks[i] = mask
			counts[i] += bits.OnesCount64(mask)
		}
	}
	return counts, nil
}
