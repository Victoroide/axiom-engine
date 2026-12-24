package mcpserver

import "sync"

const (
	// callerBodiesBytes is how much one caller can have at the same time in the
	// bodies of its open requests. It is more than 70 of the largest bodies that
	// the default limits allow.
	callerBodiesBytes = 64 << 20
	// allBodiesBytes is the same for all callers together, apart from the room
	// that each caller always has.
	allBodiesBytes = 128 << 20
	// minArrivingBytes is what a smaller body counts while it arrives.
	minArrivingBytes = 32 << 10
)

// arrivingBodies limits the bodies of all open requests, for each caller and for
// all together. Each caller always has room for one body of the largest length,
// so the slow connections of some callers never shut out another.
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
	if own := a.bytes[caller]; own > 0 && own+length > limit && (own+length > callerBodiesBytes || a.total+length > allBodiesBytes) {
		return nil, false
	}
	return a.add(caller, length), true
}

// keep counts a body that has arrived until its request ends, because the library
// keeps it that long. It is never refused, because the length that it had to
// announce was admitted before.
func (a *arrivingBodies) keep(caller string, length int) (release func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.add(caller, int64(length))
}

// add counts length for the caller until release is called. It needs a.mu.
func (a *arrivingBodies) add(caller string, length int64) (release func()) {
	a.bytes[caller] += length
	a.total += length
	return sync.OnceFunc(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.total -= length
		if a.bytes[caller] -= length; a.bytes[caller] == 0 {
			delete(a.bytes, caller)
		}
	})
}
