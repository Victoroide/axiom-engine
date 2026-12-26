//go:build integration

package idempotency

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// The count of all plans has one name in Redis, so this test needs a disposable server
// that nothing else uses. It runs with make test-redis.
func TestRedisServerLimitsTheBytesOfAllPlans(t *testing.T) {
	const small, limit = 1800, 2 << 20
	options, err := redis.ParseURL(os.Getenv("AXIOM_TEST_REDIS_URL"))
	if err != nil {
		t.Fatal("set AXIOM_TEST_REDIS_URL to a disposable Redis server")
	}
	client := redis.NewClient(options)
	run := uuid.NewString()
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Del(t.Context(), storedKey).Err(); err != nil {
		t.Fatal(err)
	}
	store := NewRedis(client, time.Minute, time.Minute)
	store.maxBytes = limit
	// check compares the count with the plans that are there and with their memory.
	check := func() (plans int, counted, used int64) {
		t.Helper()
		members, err := client.ZRange(t.Context(), storedKey, 1, -1).Result()
		if err != nil {
			t.Fatal(err)
		}
		if used, err = client.MemoryUsage(t.Context(), storedKey, 0).Result(); err != nil {
			t.Fatal(err)
		}
		sum := int64(0)
		for _, member := range members {
			fields := strings.Fields(member)
			size, _ := strconv.ParseInt(fields[0], 10, 64)
			memory, err := client.MemoryUsage(t.Context(), fields[2], 0).Result()
			if err != nil {
				t.Fatalf("a counted plan is not there: %v", err)
			}
			sum, used = sum+size, used+memory
		}
		score, err := client.ZScore(t.Context(), storedKey, "bytes").Result()
		if counted = int64(score); err != nil || counted != sum || counted > limit {
			t.Errorf("%d plans with %d bytes, counted as %d, %v", len(members), sum, counted, err)
		}
		return len(members), counted, used
	}
	for i := range small {
		storeInRedis(t, store, run+strconv.Itoa(i), 1)
	}
	before, counted, used := check()
	if before < 3*maxDropped || used > counted {
		t.Errorf("%d small plans use %d bytes, counted as %d", before, used, counted)
	}
	start := time.Now()
	storeInRedis(t, store, run+"large", 1_000_000)
	took := time.Since(start)
	after, _, _ := check()
	t.Logf("%d plans used %d bytes, counted as %d; a large one took %v and left %d", before, used, counted, took, after)
	if after >= before-maxDropped {
		t.Errorf("a large plan left %d of %d", after, before)
	}
	if _, state, err := store.Begin(t.Context(), run+"large", "body"); err != nil || state != Replay {
		t.Errorf("the large plan is %v, %v", state, err)
	}
	if _, state, err := store.Begin(t.Context(), run+"0", "body"); err != nil || state != Acquired {
		t.Errorf("the oldest plan is %v, %v", state, err)
	}
}
