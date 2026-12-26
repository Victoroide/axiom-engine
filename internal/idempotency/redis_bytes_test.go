package idempotency

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestRedis(t *testing.T, maxBytes int) (*miniredis.Miniredis, *Redis) {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewRedis(client, time.Hour, time.Minute)
	store.maxBytes = maxBytes
	return server, store
}

func storeInRedis(t *testing.T, store *Redis, key string, size int) {
	t.Helper()
	reservation, state, err := store.Begin(t.Context(), key, "body")
	if err != nil || state != Acquired {
		t.Fatalf("begin %s: %v, %v", key, state, err)
	}
	if err := store.Complete(t.Context(), key, reservation.Token, Response{Status: 200, Body: bytes.Repeat([]byte("x"), size)}); err != nil {
		t.Fatalf("complete %s: %v", key, err)
	}
}

func TestRedisLimitsTheBytesOfAllPlans(t *testing.T) {
	server, store := newTestRedis(t, 1<<20)
	for i := range 40 {
		storeInRedis(t, store, fmt.Sprint(i), 60_000)
		time.Sleep(2 * time.Millisecond) // The order has milliseconds.
	}
	kept, total := 0, 0 // With what each plan takes beside its own bytes.
	for i := range 40 {
		response := server.HGet(redisKey(fmt.Sprint(i)), "response")
		if response != "" {
			kept++
			total += len(response) + entryBytes
		} else if kept > 0 {
			t.Errorf("plan %d is gone, but an older one is not", i)
		}
	}
	counted, err := server.ZScore(storedKey, "bytes")
	if err != nil || int(counted) != total || total > 1<<20 || kept != 12 {
		t.Errorf("%d plans with %d bytes, counted as %v, %v", kept, total, counted, err)
	}
	if replay, state, err := store.Begin(t.Context(), "39", "body"); err != nil || state != Replay || len(replay.Response.Body) != 60_000 {
		t.Errorf("the newest plan is %v, %v", state, err)
	}
	if _, state, err := store.Begin(t.Context(), "0", "body"); err != nil || state != Acquired {
		t.Errorf("the oldest plan is %v, %v", state, err)
	}
}

// The entry of an expired plan must not take a newer plan with the same key along.
func TestRedisKeepsANewerPlanWithTheSameKey(t *testing.T) {
	server, store := newTestRedis(t, 200_000)
	storeInRedis(t, store, "again", 60_000)
	server.Del(redisKey("again")) // As at the end of its time.
	time.Sleep(2 * time.Millisecond)
	storeInRedis(t, store, "again", 60_000)
	time.Sleep(2 * time.Millisecond)
	storeInRedis(t, store, "other", 60_000)
	for _, key := range []string{"again", "other"} {
		if _, state, err := store.Begin(t.Context(), key, "body"); err != nil || state != Replay {
			t.Errorf("%s is %v, %v", key, state, err)
		}
	}
	if members, err := server.ZMembers(storedKey); err != nil || len(members) != 3 {
		t.Errorf("counted plans = %q, %v", members, err)
	}
}

// Small plans take more memory for their keys than for themselves. One large plan can push
// out many of them, in several short scripts, and none stays without being counted.
func TestRedisCountsSmallPlansWhole(t *testing.T) {
	const small, limit = 1800, 2 << 20
	server, store := newTestRedis(t, limit)
	for i := range small {
		storeInRedis(t, store, fmt.Sprint(i), 1)
	}
	if plans := len(server.Keys()) - 1; plans < 3*maxDropped || plans*entryBytes > limit {
		t.Fatalf("%d small plans", plans)
	}
	storeInRedis(t, store, "large", 1_000_000)
	total := 0
	for _, key := range server.Keys() {
		if key != storedKey {
			total += len(server.HGet(key, "response")) + entryBytes
		}
	}
	counted, err := server.ZScore(storedKey, "bytes")
	if members, _ := server.ZMembers(storedKey); err != nil || int(counted) != total || total > limit || len(members) != len(server.Keys()) {
		t.Errorf("%d plans with %d bytes, %d counted with %v, %v", len(server.Keys())-1, total, len(members)-1, counted, err)
	}
	if _, state, err := store.Begin(t.Context(), "large", "body"); err != nil || state != Replay {
		t.Errorf("the large plan is %v, %v", state, err)
	}
}

// failingPipeline fails the pipelines after the first ones.
type failingPipeline struct{ left int }

func (f *failingPipeline) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (f *failingPipeline) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (f *failingPipeline) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, commands []redis.Cmder) error {
		if f.left--; f.left < 0 {
			return errors.New("connection lost")
		}
		return next(ctx, commands)
	}
}

// A stored plan goes to its caller even if the old ones cannot be dropped, and the next
// plan drops them.
func TestRedisKeepsAPlanWhoseOldOnesStay(t *testing.T) {
	server, store := newTestRedis(t, 200_000)
	storeInRedis(t, store, "old", 100_000)
	time.Sleep(2 * time.Millisecond)
	lost := &failingPipeline{left: 1}
	store.client.(*redis.Client).AddHook(lost)
	storeInRedis(t, store, "new", 100_000)
	for _, key := range []string{"old", "new"} {
		if _, state, err := store.Begin(t.Context(), key, "body"); err != nil || state != Replay {
			t.Errorf("%s is %v, %v", key, state, err)
		}
	}
	if counted, err := server.ZScore(storedKey, "bytes"); err != nil || counted < 200_000 {
		t.Errorf("counted %v, %v", counted, err)
	}
	lost.left = 10
	time.Sleep(2 * time.Millisecond)
	storeInRedis(t, store, "next", 10_000)
	if members, err := server.ZMembers(storedKey); err != nil || len(members) != 3 || server.Exists(redisKey("old")) {
		t.Errorf("counted plans = %q, %v", members, err)
	}
	// Without an answer of Redis the plan is not stored, and the caller learns that.
	lost.left = 0
	if err := store.Complete(t.Context(), "last", "token", Response{Status: 200}); err == nil {
		t.Error("a plan that was not stored has no error")
	}
}

// The clock of one replica does not decide which plan is the oldest.
func TestRedisOrdersPlansByItsOwnClock(t *testing.T) {
	server, store := newTestRedis(t, 1<<20)
	server.SetTime(time.UnixMilli(1_800_000_000_123))
	storeInRedis(t, store, "a", 1)
	members, err := server.ZMembers(storedKey)
	if err != nil || len(members) != 2 {
		t.Fatalf("counted plans = %q, %v", members, err)
	}
	if at, err := server.ZScore(storedKey, members[1]); err != nil || at != 1_800_000_000_123 {
		t.Errorf("stored at %v, %v", at, err)
	}
}

// afterPipeline learns from each pipeline whether it stored a response, and the keys of the
// responses it dropped. The request goes on after that.
type afterPipeline func(stored bool, dropped []string)

func (f afterPipeline) DialHook(next redis.DialHook) redis.DialHook          { return next }
func (f afterPipeline) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (f afterPipeline) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, commands []redis.Cmder) error {
		err := next(ctx, commands)
		stored, dropped := false, []string{}
		for _, command := range commands {
			if args := command.Args(); len(args) > 3 {
				script := fmt.Sprint(args[1])
				stored = stored || strings.Contains(script, "'response', ARGV[2]")
				if strings.Contains(script, "return redis.call('DEL'") {
					dropped = append(dropped, fmt.Sprint(args[3]))
				}
			}
		}
		f(stored, dropped)
		return err
	}
}

// All requests have stored their plans before the first one drops, so all of them have been
// told the same old plans.
func TestRedisDropsEachPlanOnce(t *testing.T) {
	const small, large = 300, 16
	server, store := newTestRedis(t, small*(entryBytes+200))
	for i := range small {
		storeInRedis(t, store, fmt.Sprint(i), 60)
	}
	var stored sync.WaitGroup
	stored.Add(large)
	var mu sync.Mutex
	drops := map[string]int{}
	store.client.AddHook(afterPipeline(func(isStored bool, dropped []string) {
		if isStored {
			stored.Done()
			stored.Wait()
		}
		mu.Lock()
		defer mu.Unlock()
		for _, key := range dropped {
			drops[key]++
		}
	}))
	var requests sync.WaitGroup
	for i := range large {
		requests.Go(func() { storeInRedis(t, store, fmt.Sprint("large", i), 10_000) })
	}
	requests.Wait()
	twice := 0
	for _, times := range drops {
		if times > 1 {
			twice++
		}
	}
	if len(drops) < small/2 || twice != 0 {
		t.Errorf("%d plans dropped, %d of them more than once", len(drops), twice)
	}
	if counted, err := server.ZScore(storedKey, "bytes"); err != nil || int(counted) > store.maxBytes {
		t.Errorf("%v bytes are counted, %v", counted, err)
	}
}

func TestRedisKeepsAPlanWhoseRequestEndsWhileItWaits(t *testing.T) {
	server, store := newTestRedis(t, 100_000)
	// Within one millisecond, no plan is older than the other.
	now := time.Now()
	server.SetTime(now)
	storeInRedis(t, store, "old", 60_000)
	server.SetTime(now.Add(time.Second))
	reservation, _, err := store.Begin(t.Context(), "new", "body")
	if err != nil {
		t.Fatal(err)
	}
	store.dropping <- struct{}{} // Another request drops.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.client.AddHook(afterPipeline(func(stored bool, _ []string) {
		if stored {
			cancel()
		}
	}))
	if err := store.Complete(ctx, "new", reservation.Token, Response{Status: 200, Body: make([]byte, 60_000)}); err != nil {
		t.Errorf("the plan was not stored: %v", err)
	}
	<-store.dropping
	server.SetTime(now.Add(2 * time.Second))
	storeInRedis(t, store, "next", 1)
	for key, want := range map[string]State{"old": Acquired, "new": Replay, "next": Replay} {
		if _, state, err := store.Begin(t.Context(), key, "body"); err != nil || state != want {
			t.Errorf("%s: %v, %v", key, state, err)
		}
	}
}

// Replicas that store plans at the same time drop the same old ones, but each of these
// leaves the count once.
func TestRedisCountsForSeveralReplicas(t *testing.T) {
	const limit = 200_000
	server, first := newTestRedis(t, limit)
	var replicas sync.WaitGroup
	for replica := range 4 {
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		store := NewRedis(client, time.Hour, time.Minute)
		store.maxBytes = limit
		replicas.Go(func() {
			for i := range 100 {
				key := fmt.Sprintf("%d-%d", replica, i)
				reservation, _, err := store.Begin(t.Context(), key, "body")
				if err == nil {
					err = store.Complete(t.Context(), key, reservation.Token, Response{Status: 200, Body: make([]byte, 10_000)})
				}
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	replicas.Wait()
	storeInRedis(t, first, "last", 1)
	total := 0
	for _, key := range server.Keys() {
		if key != storedKey {
			total += len(server.HGet(key, "response")) + entryBytes
		}
	}
	if counted, err := server.ZScore(storedKey, "bytes"); err != nil || int(counted) != total || total > limit || total < limit/2 {
		t.Errorf("%d bytes are stored, counted as %v, %v", total, counted, err)
	}
}
