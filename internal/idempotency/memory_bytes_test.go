package idempotency

import (
	"context"
	"crypto/rand"
	"fmt"
	"testing"
	"time"
)

func TestMemoryLimitsTheBytesOfAllPlans(t *testing.T) {
	m := NewMemory(time.Hour, 10_000)
	body := make([]byte, 1<<20)
	_, _ = rand.Read(body) // Cannot be compressed.
	for i := range 100 {
		key := fmt.Sprint(i)
		reservation, _, _ := m.Begin(context.Background(), key, "f")
		if err := m.Complete(context.Background(), key, reservation.Token, Response{Status: 200, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	total := 0
	for _, e := range m.entries {
		total += len(e.Response.Body)
	}
	if total != m.bytes || total > maxStoredBytes || len(m.entries) < 40 {
		t.Errorf("%d plans with %d bytes, counted as %d", len(m.entries), total, m.bytes)
	}
	if _, state, _ := m.Begin(context.Background(), "99", "f"); state != Replay {
		t.Errorf("the newest plan is %v", state)
	}
}
