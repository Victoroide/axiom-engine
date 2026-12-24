package idempotency

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

func TestMemoryExpiryAndOldestEviction(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	store := NewMemory(time.Hour, 2)
	store.now = func() time.Time { return now }
	first, _, _ := store.Begin(ctx, "first", "body")
	if err := store.Complete(ctx, "first", first.Token, Response{Status: 200, Body: []byte("ok")}); err != nil {
		t.Fatal(err)
	}
	second, _, _ := store.Begin(ctx, "second", "body")
	if err := store.Complete(ctx, "second", second.Token, Response{Status: 200}); err != nil {
		t.Fatal(err)
	}
	third, _, _ := store.Begin(ctx, "third", "body")
	if err := store.Complete(ctx, "third", third.Token, Response{Status: 200}); err != nil {
		t.Fatal(err)
	}
	if len(store.entries) != 2 {
		t.Fatal("entry bound exceeded")
	}
	if _, ok := store.entries["first"]; ok {
		t.Fatal("oldest entry retained")
	}
	now = now.Add(time.Hour)
	_, state, _ := store.Begin(ctx, "second", "body")
	if state != Acquired || len(store.entries) != 1 {
		t.Fatalf("state=%d entries=%d", state, len(store.entries))
	}
}

func TestMemoryOwnershipAndResponseCopies(t *testing.T) {
	ctx := context.Background()
	store := NewMemory(time.Hour, 1)
	old, _, _ := store.Begin(ctx, "key", "body")
	if err := store.Abort(ctx, "key", old.Token); err != nil {
		t.Fatal(err)
	}
	current, _, _ := store.Begin(ctx, "key", "body")
	if err := store.Abort(ctx, "key", old.Token); err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(ctx, "key", old.Token, Response{Status: 200}); err != nil {
		t.Fatal(err)
	}
	_, state, _ := store.Begin(ctx, "key", "body")
	if state != InProgress {
		t.Fatal("stale owner removed or completed a newer reservation")
	}
	body := []byte("ok")
	if err := store.Complete(ctx, "key", current.Token, Response{Status: 200, Body: body}); err != nil {
		t.Fatal(err)
	}
	body[0] = 'x'
	replay, state, _ := store.Begin(ctx, "key", "body")
	if state != Replay || string(replay.Response.Body) != "ok" {
		t.Fatal("response was not copied")
	}
	replay.Response.Body[0] = 'x'
	replay, _, _ = store.Begin(ctx, "key", "body")
	if string(replay.Response.Body) != "ok" {
		t.Fatal("replay mutated storage")
	}
}

func TestMemoryInFlightDoesNotExpireWithResponseTTL(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	store := NewMemory(time.Second, 10)
	store.now = func() time.Time { return now }
	owner, _, _ := store.Begin(ctx, "key", "body")
	now = now.Add(2 * time.Second)
	_, state, err := store.Begin(ctx, "key", "body")
	if err != nil || state != InProgress {
		t.Fatalf("running reservation expired: state=%d err=%v", state, err)
	}
	if err := store.Complete(ctx, "key", owner.Token, Response{Status: 200}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	_, state, err = store.Begin(ctx, "key", "body")
	if err != nil || state != Acquired {
		t.Fatalf("successful response did not expire: state=%d err=%v", state, err)
	}
}

func TestMemoryOwnsResponseContentType(t *testing.T) {
	app := fiber.New()
	c := app.AcquireCtx(&fasthttp.RequestCtx{})
	defer app.ReleaseCtx(c)
	c.Set("Content-Type", "application/json; charset=utf-8")
	store := NewMemory(time.Hour, 1)
	owner, _, err := store.Begin(c.Context(), "key", "body")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(c.Context(), "key", owner.Token, Response{Status: 200, ContentType: c.GetRespHeader("Content-Type")}); err != nil {
		t.Fatal(err)
	}
	c.Set("Content-Type", "text/html; charset=utf-8")
	replay, state, err := store.Begin(c.Context(), "key", "body")
	if err != nil || state != Replay || replay.Response.ContentType != "application/json; charset=utf-8" {
		t.Fatalf("state=%d content_type=%q err=%v", state, replay.Response.ContentType, err)
	}
}

func TestMemoryRunningReservationSurvivesEviction(t *testing.T) {
	ctx := context.Background()
	store := NewMemory(time.Hour, 1)

	resA, state, err := store.Begin(ctx, "a", "body-a")
	if err != nil || state != Acquired {
		t.Fatalf("begin a: state=%d err=%v", state, err)
	}
	resB, state, err := store.Begin(ctx, "b", "body-b")
	if err != nil || state != Acquired {
		t.Fatalf("begin b: state=%d err=%v", state, err)
	}
	if err := store.Complete(ctx, "b", resB.Token, Response{Status: 200, Body: []byte("plan-b")}); err != nil {
		t.Fatal(err)
	}

	_, state, err = store.Begin(ctx, "a", "body-a")
	if err != nil || state != InProgress {
		t.Fatalf("retry a while running: state=%d err=%v (want InProgress=%d)", state, err, InProgress)
	}
	if err := store.Complete(ctx, "a", resA.Token, Response{Status: 200, Body: []byte("plan-a")}); err != nil {
		t.Fatal(err)
	}

	replayA, state, err := store.Begin(ctx, "a", "body-a")
	if err != nil || state != Replay || string(replayA.Response.Body) != "plan-a" {
		t.Fatalf("replay a: state=%d body=%q err=%v", state, replayA.Response.Body, err)
	}
	_, state, err = store.Begin(ctx, "b", "body-b")
	if err != nil || state != Acquired {
		t.Fatalf("begin b after eviction: state=%d err=%v (want Acquired=%d)", state, err, Acquired)
	}
}

func TestMemoryManyRunningReservationsExceedingLimit(t *testing.T) {
	ctx := context.Background()
	store := NewMemory(time.Hour, 1)
	const total = 100

	reservations := make([]Reservation, total)
	for i := range total {
		key := fmt.Sprintf("key-%03d", i)
		res, state, err := store.Begin(ctx, key, "body")
		if err != nil || state != Acquired {
			t.Fatalf("begin %s: state=%d err=%v", key, state, err)
		}
		reservations[i] = res
	}
	for i := range total {
		key := fmt.Sprintf("key-%03d", i)
		_, state, err := store.Begin(ctx, key, "body")
		if err != nil || state != InProgress {
			t.Fatalf("retry %s while running: state=%d err=%v", key, state, err)
		}
	}

	var wg sync.WaitGroup
	errs := make(chan error, total)
	for i := range total {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("key-%03d", i)
			if err := store.Complete(ctx, key, reservations[i].Token, Response{Status: 200, Body: []byte(key)}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if len(store.entries) != 1 || len(store.order) != 1 {
		t.Fatalf("entries=%d order=%d (want 1 stored response)", len(store.entries), len(store.order))
	}
	kept := store.order[0]
	replay, state, err := store.Begin(ctx, kept, "body")
	if err != nil || state != Replay || string(replay.Response.Body) != kept {
		t.Fatalf("replay %s: state=%d body=%q err=%v", kept, state, replay.Response.Body, err)
	}
}

func TestMemoryReusedExpiredKeyAppearsOnceInOrder(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	store := NewMemory(time.Hour, 4)
	store.now = func() time.Time { return now }

	resA, state, err := store.Begin(ctx, "a", "body")
	if err != nil || state != Acquired {
		t.Fatalf("first begin a: state=%d err=%v", state, err)
	}
	if err := store.Complete(ctx, "a", resA.Token, Response{Status: 200, Body: []byte("a-1")}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(10 * time.Minute)
	resB, state, err := store.Begin(ctx, "b", "body")
	if err != nil || state != Acquired {
		t.Fatalf("begin b: state=%d err=%v", state, err)
	}
	if err := store.Complete(ctx, "b", resB.Token, Response{Status: 200, Body: []byte("b-1")}); err != nil {
		t.Fatal(err)
	}

	// Advance past a's expiry while b is still live.
	now = now.Add(50 * time.Minute)
	resA2, state, err := store.Begin(ctx, "a", "body")
	if err != nil || state != Acquired {
		t.Fatalf("second begin a: state=%d err=%v", state, err)
	}
	if err := store.Complete(ctx, "a", resA2.Token, Response{Status: 200, Body: []byte("a-2")}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.order, []string{"b", "a"}) {
		t.Fatalf("order=%v, want [b a]", store.order)
	}

	// Advance past both expiries and reuse a again.
	now = now.Add(2 * time.Hour)
	resA3, state, err := store.Begin(ctx, "a", "body")
	if err != nil || state != Acquired {
		t.Fatalf("third begin a: state=%d err=%v", state, err)
	}
	if err := store.Complete(ctx, "a", resA3.Token, Response{Status: 200, Body: []byte("a-3")}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.order, []string{"a"}) {
		t.Fatalf("order=%v, want [a]", store.order)
	}
	replay, state, err := store.Begin(ctx, "a", "body")
	if err != nil || state != Replay || string(replay.Response.Body) != "a-3" {
		t.Fatalf("replay a: state=%d body=%q err=%v", state, replay.Response.Body, err)
	}
}

func TestMemoryRunningReservationsDoNotEvictStoredResponses(t *testing.T) {
	ctx := t.Context()
	store := NewMemory(time.Hour, 2)
	mustAcquire(t, store, "a")
	stored := mustAcquire(t, store, "b")
	if err := store.Complete(ctx, "b", stored.Token, Response{Status: 200, Body: []byte("plan-b")}); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, store, "c")
	replay, state, err := store.Begin(ctx, "b", "body")
	if err != nil || state != Replay || string(replay.Response.Body) != "plan-b" {
		t.Fatalf("retry b: state=%d body=%q err=%v, want a replay of plan-b", state, replay.Response.Body, err)
	}
}

func TestMemoryCompletesAReservationOnce(t *testing.T) {
	ctx := t.Context()
	store := NewMemory(time.Hour, 2)
	reservation := mustAcquire(t, store, "a")
	for _, body := range []string{"first", "second"} {
		if err := store.Complete(ctx, "a", reservation.Token, Response{Status: 200, Body: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	replay, state, err := store.Begin(ctx, "a", "body")
	if err != nil || state != Replay || string(replay.Response.Body) != "first" || len(store.order) != 1 {
		t.Fatalf("state=%d body=%q order=%v err=%v, want one stored first response", state, replay.Response.Body, store.order, err)
	}
}

func mustAcquire(t *testing.T, store *Memory, key string) Reservation {
	t.Helper()
	reservation, state, err := store.Begin(t.Context(), key, "body")
	if err != nil || state != Acquired {
		t.Fatalf("begin %s: state=%d err=%v", key, state, err)
	}
	return reservation
}

func TestMemoryKeepsResponsesCompressed(t *testing.T) {
	t.Parallel()
	var plan bytes.Buffer
	for i := range 20 {
		fmt.Fprintf(&plan, `{"topic":"Topic %d","explanation":"Draw the call stack of example %d and mark each frame.","resources":[]}`, i, i*i)
	}
	random := make([]byte, 5000)
	_, _ = rand.NewChaCha8([32]byte{}).Read(random)
	for name, body := range map[string][]byte{"plan": plan.Bytes(), "short": []byte(`{}`), "random": random} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := NewMemory(time.Hour, 2)
			reservation, _, err := store.Begin(t.Context(), "key", "body")
			if err != nil {
				t.Fatal(err)
			}
			want := Response{Status: 200, Body: bytes.Clone(body), ContentType: "application/json", Format: "plan-v1"}
			if err := store.Complete(t.Context(), "key", reservation.Token, want); err != nil {
				t.Fatal(err)
			}
			kept := len(store.entries["key"].Response.Body)
			if name == "plan" && kept > len(body)/3 {
				t.Errorf("the store keeps %d bytes of a plan with %d", kept, len(body))
			}
			if kept > len(body)+32 {
				t.Errorf("the store keeps %d bytes of a body with %d", kept, len(body))
			}
			var replays sync.WaitGroup
			for range 4 {
				replays.Go(func() {
					got, state, err := store.Begin(t.Context(), "key", "body")
					if err != nil || state != Replay || !reflect.DeepEqual(got.Response, want) {
						t.Errorf("replay = %v, %v, equal %t", state, err, reflect.DeepEqual(got.Response, want))
					}
				})
			}
			replays.Wait()
		})
	}
}
