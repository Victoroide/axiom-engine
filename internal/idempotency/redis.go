package idempotency

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// maxRedisBytes limits the stored responses of all replicas together, so that they leave
// room for the rate limits in the same Redis.
const maxRedisBytes = 256 << 20

// entryBytes is what a stored response takes beside its own bytes: its key, fingerprint
// and token, and its member in the sorted set.
const entryBytes = 1 << 10

// maxDropped is how many responses one script names or forgets.
const maxDropped = 500

// storedKey names the sorted set of the stored responses, by the time they were stored.
const storedKey = "axiom:idempotency:stored"

// Redis retains reservations and responses shared by application replicas.
type Redis struct {
	maxBytes   int
	client     redis.UniversalClient
	ttl        time.Duration
	pendingTTL time.Duration
	dropping   chan struct{} // Holds one value while a request drops.
}

// NewRedis constructs response storage on an existing Redis client.
// Successful responses use ttl; pendingTTL bounds abandoned reservations.
func NewRedis(client redis.UniversalClient, ttl, pendingTTL time.Duration) *Redis {
	return &Redis{maxBytes: maxRedisBytes, dropping: make(chan struct{}, 1), client: client, ttl: ttl, pendingTTL: pendingTTL}
}

func redisKey(key string) string {
	return fmt.Sprintf("axiom:idempotency:%x", sha256.Sum256([]byte(key)))
}

var beginScript = redis.NewScript(`
local existing = redis.call('HGET', KEYS[1], 'fingerprint')
if existing then
 if existing ~= ARGV[1] then return {2, ''} end
 local response = redis.call('HGET', KEYS[1], 'response')
 if response then return {1, response} end
 return {3, ''}
end
redis.call('HSET', KEYS[1], 'fingerprint', ARGV[1], 'token', ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return {0, ''}
`)

// Begin atomically reserves a key or reads its current state.
func (s *Redis) Begin(ctx context.Context, key, fingerprint string) (Reservation, State, error) {
	token := uuid.NewString()
	reservation := Reservation{Token: token}
	values, err := beginScript.Run(ctx, s.client, []string{redisKey(key)}, fingerprint, token, max(1, s.pendingTTL.Milliseconds())).Slice()
	if err != nil {
		return reservation, Acquired, err
	}
	if len(values) != 2 {
		return reservation, Acquired, fmt.Errorf("invalid reservation result")
	}
	n, ok := values[0].(int64)
	if !ok || n < 0 || n > 3 {
		return reservation, Acquired, fmt.Errorf("invalid reservation state")
	}
	if State(n) == Replay {
		encoded, ok := values[1].(string)
		if !ok {
			return Reservation{}, Acquired, fmt.Errorf("invalid stored response")
		}
		if err := json.Unmarshal([]byte(encoded), &reservation.Response); err != nil {
			return Reservation{}, Acquired, err
		}
	}
	return reservation, State(n), nil
}

var completeScript = redis.NewScript(`
if redis.call('HGET', KEYS[1], 'token') == ARGV[1] and redis.call('HEXISTS', KEYS[1], 'response') == 0 then
 redis.call('HSET', KEYS[1], 'response', ARGV[2])
 redis.call('PEXPIRE', KEYS[1], ARGV[3])
end
return 1
`)

// Complete publishes a successful response only for its reservation owner.
func (s *Redis) Complete(ctx context.Context, key, token string, response Response) error {
	encoded, err := json.Marshal(response)
	if err != nil {
		return err
	}
	// One round trip counts the response and stores it.
	member := fmt.Sprintf("%d %s %s", len(encoded)+entryBytes, token, redisKey(key))
	var named *redis.Cmd
	if _, err := s.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		named = s.count(ctx, pipe, member)
		completeScript.Eval(ctx, pipe, []string{redisKey(key)}, token, string(encoded), max(1, s.ttl.Milliseconds()))
		return nil
	}); err != nil {
		return err
	}
	// The response is stored, so its caller gets it even if the old ones cannot be dropped
	// now. They stay counted then, and the next response drops them.
	if oldest, err := named.StringSlice(); err != nil || len(oldest) == 0 {
		return nil
	}
	// One request of this replica at a time drops, because all of them would name the same
	// responses. The others wait, so that no more responses arrive than can be dropped, and
	// then count again.
	select {
	case s.dropping <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	defer func() { <-s.dropping }()
	for s.drop(ctx, s.count(ctx, s.client, "")) {
	}
	return nil
}

// countScript counts a response, if one is given, and names the oldest ones above the
// limit. They are only a part if there are many, because Redis runs no other command
// during a script. The member 'bytes' has the size of all responses as its score. That is
// far below any time in milliseconds, so it is the first member, and the oldest response
// the second. Responses that have expired are the oldest, so they go before all others.
var countScript = redis.NewScript(`
if ARGV[1] ~= '' then
 local now = redis.call('TIME')
 redis.call('ZADD', KEYS[1], now[1] * 1000 + math.floor(now[2] / 1000), ARGV[1])
 redis.call('ZINCRBY', KEYS[1], string.match(ARGV[1], '^%d+'), 'bytes')
 redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
local over = tonumber(redis.call('ZSCORE', KEYS[1], 'bytes') or 0) - ARGV[3]
local oldest = {}
while over > 0 and #oldest < tonumber(ARGV[4]) do
 local member = redis.call('ZRANGE', KEYS[1], #oldest + 1, #oldest + 1)[1]
 if not member then break end
 oldest[#oldest + 1] = member
 over = over - string.match(member, '^%d+')
end
return oldest
`)

func (s *Redis) count(ctx context.Context, client redis.Scripter, member string) *redis.Cmd {
	return countScript.Eval(ctx, client, []string{storedKey}, member, max(1, s.ttl.Milliseconds()), s.maxBytes, maxDropped)
}

// A newer request can have the same key, but not the same token.
var dropScript = redis.NewScript(`
if redis.call('HGET', KEYS[1], 'token') == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`)

// Two replicas can drop the same response, but only one takes it out of the count.
var forgetScript = redis.NewScript(`
for _, member in ipairs(ARGV) do
 if redis.call('ZREM', KEYS[1], member) == 1 then
  redis.call('ZINCRBY', KEYS[1], '-' .. string.match(member, '^%d+'), 'bytes')
 end
end
return 1
`)

// drop deletes the responses that a count has named and takes them out of the count last,
// so that a failure in between counts too much and not too little. It reports whether there
// can be more. Each script names one key only, as those above do.
func (s *Redis) drop(ctx context.Context, named *redis.Cmd) (more bool) {
	oldest, err := named.StringSlice()
	if err != nil || len(oldest) == 0 {
		return false
	}
	_, err = s.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		members := make([]any, len(oldest))
		for i, member := range oldest {
			members[i] = member
			if fields := strings.Fields(member); len(fields) == 3 {
				dropScript.Eval(ctx, pipe, []string{fields[2]}, fields[1])
			}
		}
		return forgetScript.Eval(ctx, pipe, []string{storedKey}, members...).Err()
	})
	return err == nil && len(oldest) == maxDropped
}

var abortScript = redis.NewScript(`
if redis.call('HGET', KEYS[1], 'token') == ARGV[1] and redis.call('HEXISTS', KEYS[1], 'response') == 0 then
 redis.call('DEL', KEYS[1])
end
return 1
`)

// Abort releases a failed reservation without removing a newer one.
func (s *Redis) Abort(ctx context.Context, key, token string) error {
	return abortScript.Run(ctx, s.client, []string{redisKey(key)}, token).Err()
}
