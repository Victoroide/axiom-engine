package graph

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync/atomic"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// Snapshot pairs an immutable curriculum graph with the digest of its source bytes.
type Snapshot struct {
	graph    *InMemoryGraph
	revision string
	list     topicList
	sorted   topicList
}

// topicList is the encoded list of all topics, once a request has asked for it.
type topicList struct{ data atomic.Pointer[[]byte] }

// read encodes the list if none is there yet. Early callers do not wait for each
// other, so that none depends on the client of another. All get the first list.
func (l *topicList) read(ctx context.Context, g *InMemoryGraph, marshal func(any) ([]byte, error)) ([]byte, error) {
	if data := l.data.Load(); data != nil {
		return *data, ctx.Err()
	}
	topics, err := g.TopicsContext(ctx, "")
	if err != nil {
		return nil, err
	}
	data, err := marshal(domain.TopicsResponse{Topics: topics})
	if err != nil {
		return nil, err
	}
	l.data.CompareAndSwap(nil, &data)
	return *l.data.Load(), nil
}

// Graph returns the immutable in-memory graph.
func (s *Snapshot) Graph() *InMemoryGraph { return s.graph }

// Revision returns the SHA-256 of the local file, if loaded for reload.
func (s *Snapshot) Revision() string { return s.revision }

// TopicList returns the encoded list of all topics. All callers share it, so they
// must not change it.
func (s *Snapshot) TopicList(ctx context.Context) ([]byte, error) {
	return s.list.read(ctx, s.graph, json.Marshal)
}

// SortedTopicList is TopicList as domain.MarshalSorted encodes it.
func (s *Snapshot) SortedTopicList(ctx context.Context) ([]byte, error) {
	return s.sorted.read(ctx, s.graph, domain.MarshalSorted)
}

// Curriculum is the source of the current snapshot for a serving process.
type Curriculum struct {
	current atomic.Pointer[Snapshot]
}

// NewCurriculum makes initial available to readers.
func NewCurriculum(initial *Snapshot) *Curriculum {
	c := &Curriculum{}
	c.current.Store(initial)
	return c
}

// StaticCurriculum wraps a startup-only graph.
func StaticCurriculum(g *InMemoryGraph) *Curriculum {
	return NewCurriculum(&Snapshot{graph: g})
}

// Current pins one immutable snapshot. Call it once per graph invocation.
func (c *Curriculum) Current() *Snapshot { return c.current.Load() }

// Publish replaces the active snapshot unless its source bytes are identical.
func (c *Curriculum) Publish(next *Snapshot) bool {
	for {
		active := c.Current()
		if next.revision == active.revision {
			return false
		}
		if c.current.CompareAndSwap(active, next) {
			return true
		}
	}
}

var errNotRegular = errors.New("graph file must be a regular file")

// LoadFailureClass names why LoadSnapshot failed without the path or a text of
// the file.
func LoadFailureClass(err error) string {
	_, system := errors.AsType[*fs.PathError](err)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	case errors.Is(err, errNotRegular):
		return "not_regular"
	case errors.Is(err, errGraphBytes):
		return "too_large"
	case system:
		return "unreadable"
	default:
		return "invalid"
	}
}

// LoadSnapshot opens one local regular file and validates and hashes the same byte stream.
func LoadSnapshot(ctx context.Context, path string) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(path)
	if err != nil {
		return nil, fmt.Errorf("open graph: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat graph: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	if info.Size() > maxGraphBytes {
		return nil, errGraphBytes
	}
	return decodeSnapshot(ctx, f)
}

func decodeSnapshot(ctx context.Context, r io.Reader) (*Snapshot, error) {
	digest := sha256.New()
	g, err := decode(io.TeeReader(r, digest), ctx.Err)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Snapshot{graph: g, revision: hex.EncodeToString(digest.Sum(nil))}, nil
}
