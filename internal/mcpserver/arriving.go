package mcpserver

import "sync"

const (
	// callerBodiesBytes is how much one caller can send at the same time in
	// request bodies. It is more than 70 of the largest bodies that the default
	// limits allow.
	callerBodiesBytes = 64 << 20
	// allBodiesBytes is how much all callers together can send at the same time,
	// apart from the first body of each caller.
	allBodiesBytes = 128 << 20
	// minArrivingBytes is what a smaller body counts.
	minArrivingBytes = 32 << 10
)

// arrivingBodies limits the bodies that are still arriving, for each caller and
// for all together. A caller that sends nothing else is always admitted, so the
// slow connections of some callers never shut out another.
type arrivingBodies struct {
	mu    sync.Mutex
	bytes map[string]int64
	total int64
}

// admit reserves room for a body of this length, or for limit if the length is
// unknown or above it. It never waits: a body that waits unread would hold up the
// other requests on its HTTP/2 connection. The caller of admit must call release
// when the body has arrived or failed.
func (a *arrivingBodies) admit(caller string, length, limit int64) (release func(), ok bool) {
	if length < 0 || length > limit {
		length = limit
	}
	length = max(length, minArrivingBytes)
	a.mu.Lock()
	defer a.mu.Unlock()
	if own := a.bytes[caller]; own > 0 && (own+length > callerBodiesBytes || a.total+length > allBodiesBytes) {
		return nil, false
	}
	a.bytes[caller] += length
	a.total += length
	return sync.OnceFunc(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.total -= length
		if a.bytes[caller] -= length; a.bytes[caller] == 0 {
			delete(a.bytes, caller)
		}
	}), true
}
