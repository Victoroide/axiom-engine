package mcpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestArrivingBodiesCountsEachCaller(t *testing.T) {
	const limit = 1 << 20
	for _, tc := range []struct {
		name   string
		length int64
		fit    int
	}{
		{"at the limit", limit, 64},
		{"half the limit", limit / 2, 128},
		{"length unknown", -1, 64},
		{"length over the limit", limit + 1, 64},
		{"small", 100, 2048},
		{"empty", 0, 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := &arrivingBodies{bytes: map[string]int64{}}
			releases := make([]func(), 0, tc.fit)
			for i := range tc.fit {
				release, ok := bodies.admit("first", tc.length, limit)
				if !ok {
					t.Fatalf("body %d of %d was refused", i+1, tc.fit)
				}
				releases = append(releases, release)
			}
			if _, ok := bodies.admit("first", 0, limit); ok {
				t.Error("a body over the limit was admitted")
			}
			second, ok := bodies.admit("second", tc.length, limit)
			if !ok {
				t.Fatal("another caller was refused")
			}
			second()
			// A second call must not free the room of another body.
			releases[0]()
			releases[0]()
			if release, ok := bodies.admit("first", tc.length, limit); !ok {
				t.Error("the room of an ended body stayed taken")
			} else if _, ok := bodies.admit("first", tc.length, limit); ok {
				t.Error("one ended body made room for two")
			} else {
				release()
			}
			for _, release := range releases {
				release()
			}
			if len(bodies.bytes) != 0 || bodies.total != 0 {
				t.Errorf("callers without a body are kept: %v, %d bytes", bodies.bytes, bodies.total)
			}
		})
	}
}

// TestArrivingBodiesLimitsAllCallers takes the room of all callers with two of
// them. Every other caller can still send one body at a time.
func TestArrivingBodiesLimitsAllCallers(t *testing.T) {
	const limit = 1 << 20
	bodies := &arrivingBodies{bytes: map[string]int64{}}
	var first func()
	for _, caller := range []string{"first", "second"} {
		for i := range 64 {
			release, ok := bodies.admit(caller, limit, limit)
			if !ok {
				t.Fatalf("body %d of the %s caller was refused", i+1, caller)
			}
			first = release
		}
	}
	for _, caller := range []string{"third", "fourth"} {
		release, ok := bodies.admit(caller, limit, limit)
		if !ok {
			t.Fatalf("the only body of the %s caller was refused", caller)
		}
		if _, ok := bodies.admit(caller, 0, limit); ok {
			t.Errorf("the %s caller has two bodies above the limit for all", caller)
		}
		release()
		if release, ok = bodies.admit(caller, limit, limit); !ok {
			t.Fatalf("the next body of the %s caller was refused", caller)
		}
		release()
	}
	first()
	small, ok := bodies.admit("third", 0, limit)
	if !ok {
		t.Fatal("the only body of a caller was refused")
	}
	defer small()
	if _, ok := bodies.admit("third", 0, limit); !ok {
		t.Error("an ended body made no room for the other callers")
	}
}

// TestRemoteHandlerCountsOnlyArrivingBodies holds more requests of one caller
// after their bodies than could arrive at the same time.
func TestRemoteHandlerCountsOnlyArrivingBodies(t *testing.T) {
	const requests = 90
	waiting, proceed := make(chan struct{}, requests), make(chan struct{})
	finish := sync.OnceFunc(func() { close(proceed) })
	defer finish()
	gate := &recordingGate{authorize: func(http.ResponseWriter, *http.Request, Operation) bool {
		waiting <- struct{}{}
		<-proceed
		return true
	}}
	srv := httptest.NewUnstartedServer(remoteHandler(t, &countingPlanner{}, RemoteOptions{Gate: gate, Caller: func(*http.Request) string { return "caller" }}))
	srv.EnableHTTP2 = true // All requests share one connection.
	srv.StartTLS()
	t.Cleanup(srv.Close)
	answers := make(chan int, requests)
	for range requests {
		req := streamableRequest(t, srv.URL, "tools/list", "", streamableMessage("tools/list", julyProtocol, `{}`))
		// Without a length, each body counts as much as the largest one.
		req.Body, req.ContentLength = io.NopCloser(io.MultiReader(req.Body, strings.NewReader("\n"))), -1
		go func() {
			resp, err := srv.Client().Do(req)
			if err != nil {
				answers <- 0
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.ProtoMajor != 2 {
				t.Errorf("answer over HTTP/%d", resp.ProtoMajor)
			}
			answers <- resp.StatusCode
		}()
		select {
		case <-waiting:
		case status := <-answers:
			t.Fatalf("a body that arrived alone was answered with %d", status)
		case <-time.After(10 * time.Second):
			t.Fatal("a request did not arrive")
		}
	}
	finish()
	for range requests {
		if status := <-answers; status != http.StatusOK {
			t.Errorf("status=%d", status)
		}
	}
}
