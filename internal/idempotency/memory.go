package idempotency

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

// Plans are text, so compressed they take a half to a third of the memory. The
// constructors fail only for invalid options.
var (
	compressor, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1),
		zstd.WithLowerEncoderMem(true), zstd.WithWindowSize(64<<10))
	decompressor, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
)

// maxStoredBytes limits the compressed plans in memory, whatever their number.
const maxStoredBytes = 48 << 20

type entry struct {
	Fingerprint string
	Token       string
	Response    *Response // With a compressed body.
	Expires     time.Time
}

// Memory bounds response retention within one process. Running requests hold
// their reservation until they end and do not count toward the bound.
type Memory struct {
	mu      sync.Mutex
	entries map[string]entry
	order   []string // Keys with a stored response, oldest first.
	bytes   int      // Of the compressed bodies.
	ttl     time.Duration
	max     int
	now     func() time.Time
}

// NewMemory constructs a bounded, expiring response store.
func NewMemory(ttl time.Duration, maxEntries int) *Memory {
	return &Memory{entries: make(map[string]entry), ttl: ttl, max: max(1, maxEntries), now: time.Now}
}

// Begin reserves a key or returns the matching reservation's state.
func (m *Memory) Begin(_ context.Context, key, fingerprint string) (Reservation, State, error) {
	reservation, state := m.reserve(key, fingerprint)
	if state != Replay {
		return reservation, state, nil
	}
	body, err := decompressor.DecodeAll(reservation.Response.Body, nil)
	if err != nil {
		return Reservation{}, state, err
	}
	reservation.Response.Body = body
	return reservation, state, nil
}

func (m *Memory) reserve(key, fingerprint string) (Reservation, State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.prune(now)
	if e, ok := m.entries[key]; ok {
		if e.Fingerprint != fingerprint {
			return Reservation{}, Mismatch
		}
		if e.Response == nil {
			return Reservation{}, InProgress
		}
		return Reservation{Response: *e.Response}, Replay
	}
	token := uuid.NewString()
	m.entries[key] = entry{Fingerprint: fingerprint, Token: token}
	return Reservation{Token: token}, Acquired
}

// prune drops expired responses. All responses have the same lifetime, so the
// oldest ones expire first.
func (m *Memory) prune(now time.Time) {
	for len(m.order) > 0 && !now.Before(m.entries[m.order[0]].Expires) {
		m.dropOldest()
	}
}

func (m *Memory) dropOldest() {
	m.bytes -= len(m.entries[m.order[0]].Response.Body)
	delete(m.entries, m.order[0])
	m.order[0] = ""
	m.order = m.order[1:]
}

// Complete publishes a response only while the caller owns the reservation.
func (m *Memory) Complete(_ context.Context, key, token string, response Response) error {
	response.Body = bytes.Clone(compressor.EncodeAll(response.Body, nil)) // Without spare capacity.
	response.ContentType = strings.Clone(response.ContentType)
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok && e.Token == token && e.Response == nil {
		now := m.now()
		m.prune(now)
		e.Response = &response
		e.Expires = now.Add(m.ttl)
		m.entries[key] = e
		m.order = append(m.order, key)
		m.bytes += len(response.Body)
		for len(m.order) > m.max || m.bytes > maxStoredBytes && len(m.order) > 1 {
			m.dropOldest()
		}
	}
	return nil
}

// Abort releases a failed request without disturbing a newer reservation.
func (m *Memory) Abort(_ context.Context, key, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok && e.Token == token && e.Response == nil {
		delete(m.entries, key)
	}
	return nil
}
