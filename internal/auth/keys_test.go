package auth

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

func TestRefreshRotationOutageAndCacheAge(t *testing.T) {
	first := newSigningKey(t, "first", jose.ES256)
	rotated := newSigningKey(t, "rotated", jose.ES256)
	unknown := newSigningKey(t, "unknown", jose.ES256)
	otherUnknown := newSigningKey(t, "other-unknown", jose.ES256)
	var published atomic.Pointer[[]byte]
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		if data := published.Load(); data != nil {
			_, _ = w.Write(*data)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	config := fixtureConfig(server)
	config.RefreshInterval = 10 * time.Second
	config.MaxKeyAge = 30 * time.Second
	verifier, setTime := fixtureVerifier(t, config)
	initial, replacement := jwks(t, first.jwk), jwks(t, rotated.jwk)
	published.Store(&initial)
	claims := claimsFor(config.Issuer)
	claims["exp"] = testTime.Add(time.Hour).Unix()
	firstToken, rotatedToken, unknownToken := sign(t, first, claims), sign(t, rotated, claims), sign(t, unknown, claims)

	if _, err := verifier.Verify(t.Context(), firstToken); err != nil {
		t.Fatal(err)
	}
	published.Store(&replacement)
	setTime(testTime.Add(9 * time.Second))
	assertRejected(t, verifier, rotatedToken, ErrInvalidToken)
	assertRequests(t, &requests, 1)

	setTime(testTime.Add(10 * time.Second))
	if _, err := verifier.Verify(t.Context(), rotatedToken); err != nil {
		t.Fatal(err)
	}
	assertRejected(t, verifier, firstToken, ErrInvalidToken)
	assertRequests(t, &requests, 2)

	published.Store(nil)
	setTime(testTime.Add(20 * time.Second))
	assertRejected(t, verifier, unknownToken, ErrInvalidToken)
	if _, err := verifier.Verify(t.Context(), rotatedToken); err != nil {
		t.Fatalf("fresh cached key during outage: %v", err)
	}
	assertRequests(t, &requests, 3)

	otherToken := sign(t, otherUnknown, claims)
	setTime(testTime.Add(29 * time.Second))
	assertRejected(t, verifier, otherToken, ErrInvalidToken)
	assertRequests(t, &requests, 3)

	setTime(testTime.Add(30 * time.Second))
	assertRejected(t, verifier, otherToken, ErrInvalidToken)
	assertRequests(t, &requests, 4)

	setTime(testTime.Add(40 * time.Second))
	assertRejected(t, verifier, rotatedToken, KeysUnavailableError{RetryAfter: 10 * time.Second})
	assertRequests(t, &requests, 5)
	published.Store(&replacement)
	setTime(testTime.Add(50 * time.Second))
	if _, err := verifier.Verify(t.Context(), rotatedToken); err != nil {
		t.Fatalf("issuer recovery: %v", err)
	}
	assertRequests(t, &requests, 6)
}

func TestConcurrentUnknownKeyRefresh(t *testing.T) {
	key := newSigningKey(t, "known", jose.ES256)
	unknown := newSigningKey(t, "unknown", jose.ES256)
	material := jwks(t, key.jwk)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(material)
	}))
	t.Cleanup(server.Close)
	config := fixtureConfig(server)
	config.RefreshInterval = 10 * time.Second
	verifier, setTime := fixtureVerifier(t, config)
	knownToken, unknownToken := sign(t, key, claimsFor(config.Issuer)), sign(t, unknown, claimsFor(config.Issuer))
	if _, err := verifier.Verify(t.Context(), knownToken); err != nil {
		t.Fatal(err)
	}
	setTime(testTime.Add(config.RefreshInterval))

	start := make(chan struct{})
	var group sync.WaitGroup
	for range 100 {
		group.Go(func() {
			<-start
			assertRejected(t, verifier, unknownToken, ErrInvalidToken)
		})
	}
	close(start)
	group.Wait()
	assertRequests(t, &requests, 2)
}

func TestRefreshRejectsInvalidKeySetsAndRedirects(t *testing.T) {
	key := newSigningKey(t, "known", jose.ES256)
	material := jwks(t, key.jwk)
	invalidUse := key.jwk
	invalidUse.Use = "enc"
	invalidAlgorithm := key.jwk
	invalidAlgorithm.Algorithm = "RS256"
	withoutID := key.jwk
	withoutID.KeyID = ""

	for _, tc := range []struct {
		name     string
		response []byte
		redirect bool
	}{
		{name: "duplicate key id", response: jwks(t, key.jwk, key.jwk)},
		{name: "private key", response: jwks(t, key.private)},
		{name: "key marked for encryption", response: jwks(t, invalidUse)},
		{name: "key algorithm mismatch", response: jwks(t, invalidAlgorithm)},
		{name: "key without an id", response: jwks(t, withoutID)},
		{name: "only a key for another algorithm", response: jwks(t, newSigningKey(t, "known", jose.RS256).jwk)},
		{name: "no keys", response: jwks(t)},
		{name: "oversized set", response: append([]byte(strings.Repeat(" ", 64*1024)), material...)},
		{name: "too many keys", response: []byte(strings.TrimSuffix(string(material), "]}") + strings.Repeat(",null", 64) + "]}")},
		{name: "redirect", redirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/keys" {
					t.Error("key request followed a redirect")
				}
				if tc.redirect {
					http.Redirect(w, r, "/unconfigured", http.StatusFound)
					return
				}
				_, _ = w.Write(tc.response)
			}))
			t.Cleanup(server.Close)
			config := fixtureConfig(server)
			config.Algorithms = []string{"ES256"}
			verifier, _ := fixtureVerifier(t, config)
			assertRejected(t, verifier, sign(t, key, claimsFor(config.Issuer)), KeysUnavailableError{RetryAfter: 30 * time.Second})
			assertRequests(t, &requests, 1)
		})
	}
}

func TestVerifyReturnsAtRefreshDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deadlineReached := make(chan struct{})
		var requests atomic.Int32
		const cleanupTime = 50 * time.Millisecond
		verifier, token, setCacheTime := refreshTimingFixture(t, func(material string) refreshTransport {
			return func(req *http.Request) (*http.Response, error) {
				if requests.Add(1) != 1 {
					return keyResponse(http.StatusServiceUnavailable, ""), nil
				}
				<-req.Context().Done()
				close(deadlineReached)
				<-time.After(cleanupTime)
				return keyResponse(http.StatusOK, material), nil
			}
		})

		start := time.Now()
		first := verifyAsync(t.Context(), verifier, token)
		<-deadlineReached
		synctest.Wait()
		finished := assertRefreshResult(t, first, KeysUnavailableError{RetryAfter: 30 * time.Second})
		if !finished.IsZero() && finished.Sub(start) != 20*time.Millisecond {
			t.Errorf("verification returned after %s, want 20ms", finished.Sub(start))
		}

		// Let the cache interval elapse while the canceled transport is still cleaning up.
		setCacheTime(testTime.Add(30 * time.Second))
		next := verifyAsync(t.Context(), verifier, token)
		synctest.Wait()
		assertRefreshResult(t, next, KeysUnavailableError{RetryAfter: time.Second})
		assertRequests(t, &requests, 1)

		<-time.After(cleanupTime)
		synctest.Wait()
		select {
		case late := <-first:
			t.Errorf("verification returned after %s, want 20ms", late.finished.Sub(start))
		default:
		}

		// A response returned after cancellation cannot populate the cache.
		assertRejected(t, verifier, token, KeysUnavailableError{RetryAfter: 30 * time.Second})
		assertRequests(t, &requests, 2)
	})
}

func TestRefreshSurvivesWhenLastWaiterLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		verifier, token, _ := refreshTimingFixture(t, func(material string) refreshTransport {
			return func(req *http.Request) (*http.Response, error) {
				if requests.Add(1) != 1 {
					return keyResponse(http.StatusServiceUnavailable, ""), nil
				}
				close(started)
				select {
				case <-release:
					return keyResponse(http.StatusOK, material), nil
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := verifyAsync(ctx, verifier, token)
		<-started
		cancel()
		synctest.Wait()
		// The caller that left receives its own cancellation at once.
		assertRefreshResult(t, result, context.Canceled)
		// The shared refresh keeps running; its result reaches the cache.
		close(release)
		synctest.Wait()
		// A valid caller arriving after the first one left is served by that
		// same refresh, and the issuer was asked exactly once.
		if _, err := verifier.Verify(t.Context(), token); err != nil {
			t.Fatalf("valid token after the first caller left: %v", err)
		}
		assertRequests(t, &requests, 1)
	})
}

func TestFailedRefreshHoldsBackForInterval(t *testing.T) {
	var requests atomic.Int32
	verifier, token, setTime := refreshTimingFixture(t, func(_ string) refreshTransport {
		return func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			return keyResponse(http.StatusServiceUnavailable, ""), nil
		}
	})
	// The interval runs from the start of a refresh, also when the refresh fails.
	assertRejected(t, verifier, token, KeysUnavailableError{RetryAfter: 30 * time.Second})
	assertRequests(t, &requests, 1)
	// Within the refresh interval the issuer is not asked again.
	setTime(testTime.Add(29 * time.Second))
	assertRejected(t, verifier, token, KeysUnavailableError{RetryAfter: time.Second})
	assertRequests(t, &requests, 1)
	// After the interval a new refresh is allowed.
	setTime(testTime.Add(30 * time.Second))
	assertRejected(t, verifier, token, KeysUnavailableError{RetryAfter: 30 * time.Second})
	assertRequests(t, &requests, 2)
}

func TestRefreshGoroutineEndsAtTimeoutAfterCallerLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, stopped := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		verifier, token, _ := refreshTimingFixture(t, func(_ string) refreshTransport {
			return func(req *http.Request) (*http.Response, error) {
				if requests.Add(1) != 1 {
					return keyResponse(http.StatusServiceUnavailable, ""), nil
				}
				close(started)
				<-req.Context().Done() // the issuer never answers
				close(stopped)
				return nil, req.Context().Err()
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		result := verifyAsync(ctx, verifier, token)
		<-started
		cancel()
		synctest.Wait()
		assertRefreshResult(t, result, context.Canceled)
		// The fetch is not abandoned with its last waiter.
		select {
		case <-stopped:
			t.Fatal("refresh stopped as soon as its last waiter left")
		default:
		}
		// It ends only when its own deadline elapses, then stops cleanly.
		<-stopped
		if elapsed := time.Since(start); elapsed != 20*time.Millisecond {
			t.Errorf("refresh ran for %s, want the 20ms refresh deadline", elapsed)
		}
		synctest.Wait()
		// The interval still holds back the next request to the issuer.
		assertRejected(t, verifier, token, KeysUnavailableError{RetryAfter: 30 * time.Second})
		assertRequests(t, &requests, 1)
	})
}

func TestRefreshContinuesForOtherWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		verifier, token, _ := refreshTimingFixture(t, func(material string) refreshTransport {
			return func(req *http.Request) (*http.Response, error) {
				if requests.Add(1) == 1 {
					close(started)
				}
				select {
				case <-release:
					return keyResponse(http.StatusOK, material), nil
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
		})

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := verifyAsync(ctx, verifier, token)
		<-started
		second := verifyAsync(t.Context(), verifier, token)
		synctest.Wait()

		cancel()
		synctest.Wait()
		assertRefreshResult(t, first, context.Canceled)
		close(release)
		synctest.Wait()
		assertRefreshResult(t, second, nil)
		assertRequests(t, &requests, 1)
	})
}

func TestSteadyRequestsSurviveOneFailedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		issuer := &fakeIssuer{answer: func(request int, material string) (*http.Response, error) {
			if request == 2 {
				return nil, errors.New("connection reset")
			}
			return keyResponse(http.StatusOK, material), nil
		}}
		verifier, token := issuer.verifier(t)
		start := time.Now()
		refused, firstRefusal := 0, time.Duration(0)
		for range 25 * 60 {
			if _, err := verifier.Verify(t.Context(), token); err != nil {
				if refused == 0 {
					firstRefusal = time.Since(start)
				}
				refused++
			}
			time.Sleep(time.Second)
		}
		if refused != 0 {
			t.Errorf("%d valid requests refused after one failed key request, the first at %s", refused, firstRefusal)
		}
		// The renewal at 5:00 fails and repeats at 5:30. Later sets last five minutes.
		issuer.assertStarted(t, start, 0, 5*time.Minute, 5*time.Minute+30*time.Second,
			10*time.Minute+30*time.Second, 15*time.Minute+30*time.Second, 20*time.Minute+30*time.Second)
	})
}

func TestOutageServesCachedKeysUntilTheyExpire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval, recovery = 30 * time.Second, 12 * time.Minute
		start := time.Now()
		issuer := &fakeIssuer{answer: func(request int, material string) (*http.Response, error) {
			if request != 1 && time.Since(start) < recovery {
				return keyResponse(http.StatusServiceUnavailable, ""), nil
			}
			return keyResponse(http.StatusOK, material), nil
		}}
		verifier, token := issuer.verifier(t)
		var failures []RefreshFailure
		verifier.ObserveRefreshFailures(func(failure RefreshFailure) { failures = append(failures, failure) })
		for elapsed := time.Duration(0); elapsed < recovery+interval; elapsed += time.Second {
			var want error
			if elapsed >= 10*time.Minute && elapsed < recovery {
				want = KeysUnavailableError{RetryAfter: interval - elapsed%interval}
			}
			if _, err := verifier.Verify(t.Context(), token); !errors.Is(err, want) {
				t.Errorf("request at %s: %v, want %v", elapsed, err, want)
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		started := []time.Duration{0}
		var reported []RefreshFailure
		for at := 5 * time.Minute; at < recovery; at += interval {
			started = append(started, at)
			reported = append(reported, RefreshFailure{Class: "status", Status: http.StatusServiceUnavailable, KeysValid: max(0, 10*time.Minute-at)})
		}
		issuer.assertStarted(t, start, append(started, recovery)...)
		if !slices.Equal(failures, reported) {
			t.Errorf("reported failures %v, want %v", failures, reported)
		}
	})
}

func TestWithdrawnKeyEndsWithTheNextRefresh(t *testing.T) {
	const published = time.Minute // When the issuer withdraws its only usable key.
	otherAlgorithm := string(jwks(t, newSigningKey(t, "key", jose.RS256).jwk))
	for name, withdrawn := range map[string]string{"empty set": `{"keys":[]}`, "only a key for another algorithm": otherAlgorithm} {
		for _, tc := range []struct {
			name     string
			quiet    time.Duration // Without requests after the withdrawal, then one each second.
			accepted time.Duration // When the last request with the withdrawn key succeeds.
		}{
			{"steady requests", 0, 5 * time.Minute},
			{"quiet until the set is due for renewal", 6 * time.Minute, 7 * time.Minute},
			{"quiet until the set expires", 9 * time.Minute, 0},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					var restored atomic.Bool
					issuer := &fakeIssuer{answer: func(_ int, material string) (*http.Response, error) {
						if time.Since(start) >= published && !restored.Load() {
							material = withdrawn
						}
						return keyResponse(http.StatusOK, material), nil
					}}
					verifier, token := issuer.verifier(t)
					var failures []RefreshFailure
					verifier.ObserveRefreshFailures(func(failure RefreshFailure) { failures = append(failures, failure) })
					verify := func() error {
						_, err := verifier.Verify(t.Context(), token)
						synctest.Wait()
						return err
					}
					if err := verify(); err != nil {
						t.Fatal(err)
					}
					time.Sleep(published + tc.quiet)
					var last time.Duration
					err := verify()
					for ; err == nil && time.Since(start) < 15*time.Minute; err = verify() {
						last = time.Since(start)
						time.Sleep(time.Second)
					}
					if last != tc.accepted {
						t.Errorf("last accepted after %s, want %s", last, tc.accepted)
					}
					// The refusal does not call the token invalid, and one refresh in
					// each interval looks for a new key.
					refresh := time.Since(start)
					if tc.accepted != 0 {
						refresh = tc.accepted
					}
					for wait := 30*time.Second - (time.Since(start) - refresh); wait > 0; wait -= time.Second {
						if want := (KeysUnavailableError{RetryAfter: wait}); !errors.Is(err, want) {
							t.Fatalf("%s before the next refresh: %v, want %v", wait, err, want)
						}
						time.Sleep(time.Second)
						if wait > time.Second {
							err = verify()
						}
					}
					if want := []RefreshFailure{{Class: "key_set"}}; !slices.Equal(failures, want) {
						t.Errorf("reported failures %v, want %v", failures, want)
					}
					restored.Store(true)
					if err := verify(); err != nil {
						t.Errorf("after the set has a usable key again: %v", err)
					}
				})
			})
		}
	}
}

func TestUnreadableKeySetKeepsCachedKeys(t *testing.T) {
	key := newSigningKey(t, "key", jose.ES256)
	for name, published := range map[string]string{
		"not JSON": "<html>", "no list": `{}`, "null list": `{"keys":null}`, "duplicate key id": string(jwks(t, key.jwk, key.jwk)),
		"oversized": strings.Repeat(" ", maxJWKSBytes) + `{"keys":[]}`, "too many keys": `{"keys":[null` + strings.Repeat(",null", maxKeys) + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				issuer := &fakeIssuer{answer: func(request int, material string) (*http.Response, error) {
					if request != 1 {
						material = published
					}
					return keyResponse(http.StatusOK, material), nil
				}}
				verifier, token := issuer.verifier(t)
				var failures []RefreshFailure
				verifier.ObserveRefreshFailures(func(failure RefreshFailure) { failures = append(failures, failure) })
				for _, step := range []struct {
					wait time.Duration
					want error
				}{{0, nil}, {5 * time.Minute, nil}, {5*time.Minute - time.Second, nil}, {time.Second, KeysUnavailableError{RetryAfter: 29 * time.Second}}} {
					time.Sleep(step.wait)
					if _, err := verifier.Verify(t.Context(), token); !errors.Is(err, step.want) {
						t.Errorf("after another %s: %v, want %v", step.wait, err, step.want)
					}
					synctest.Wait()
				}
				if want := []RefreshFailure{{Class: "key_set", KeysValid: 5 * time.Minute}, {Class: "key_set", KeysValid: time.Second}}; !slices.Equal(failures, want) {
					t.Errorf("reported failures %v, want %v", failures, want)
				}
			})
		})
	}
}

func TestRefreshLimitsHoldForMixedCallers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var running, overlapping atomic.Int32
		issuer := &fakeIssuer{answer: func(request int, material string) (*http.Response, error) {
			if running.Add(1) > 1 {
				overlapping.Add(1)
			}
			defer running.Add(-1)
			switch request % 4 {
			case 2:
				return nil, errors.New("connection reset")
			case 3:
				time.Sleep(40 * time.Second) // Outlives its deadline and the next interval.
			case 0:
				return keyResponse(http.StatusOK, "{"), nil
			}
			return keyResponse(http.StatusOK, material), nil
		}}
		verifier, known := issuer.verifier(t)
		unknown := sign(t, newSigningKey(t, "unknown", jose.ES256), longLivedClaims())
		var failed atomic.Int32
		verifier.ObserveRefreshFailures(func(RefreshFailure) { failed.Add(1) })

		var group sync.WaitGroup
		for step := range 40 * 60 {
			for caller := range 4 {
				group.Go(func() {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					token := known
					// Eight minutes without unknown keys leave the refresh to the early renewal.
					if caller%2 == 1 && step/60%12 < 4 {
						token = unknown
					}
					if caller == 3 {
						time.AfterFunc(time.Millisecond, cancel)
					}
					_, err := verifier.Verify(ctx, token)
					if token == known && err != nil && ctx.Err() == nil {
						t.Errorf("valid request refused in second %d: %v", step, err)
					}
				})
			}
			time.Sleep(time.Second)
		}
		group.Wait()
		time.Sleep(40 * time.Second)
		synctest.Wait()

		if overlapping.Load() != 0 {
			t.Errorf("%d key requests overlapped another one", overlapping.Load())
		}
		if len(issuer.started) < 32 {
			t.Fatalf("only %d key requests, so not every answer occurred several times", len(issuer.started))
		}
		for i := 1; i < len(issuer.started); i++ {
			if gap := issuer.started[i].Sub(issuer.started[i-1]); gap < 30*time.Second {
				t.Errorf("key request %d started %s after the previous one", i+1, gap)
			}
		}
		if want := len(issuer.started) - (len(issuer.started)+3)/4; int(failed.Load()) != want {
			t.Errorf("%d failures reported, want %d of %d requests", failed.Load(), want, len(issuer.started))
		}
	})
}

func TestEarlyRenewalDoesNotHoldRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rotated := newSigningKey(t, "rotated", jose.ES256)
		release := make(chan struct{})
		issuer := &fakeIssuer{answer: func(request int, material string) (*http.Response, error) {
			if request == 1 {
				return keyResponse(http.StatusOK, strings.Replace(material, `"rotated"`, `"later"`, 1)), nil
			}
			<-release
			return keyResponse(http.StatusOK, material), nil
		}}
		verifier, token := issuer.verifier(t, rotated.jwk)
		start := time.Now()
		if _, err := verifier.Verify(t.Context(), token); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Minute)
		ctx, cancel := context.WithCancel(t.Context())
		for range 3 {
			if _, err := verifier.Verify(ctx, token); err != nil {
				t.Fatal(err)
			}
		}
		if waited := time.Since(start) - 5*time.Minute; waited != 0 {
			t.Errorf("requests waited %s for the renewal", waited)
		}
		// The renewal outlives the request that started it, and a request that
		// needs the new key joins it.
		cancel()
		joined := verifyAsync(t.Context(), verifier, sign(t, rotated, longLivedClaims()))
		synctest.Wait()
		close(release)
		synctest.Wait()
		assertRefreshResult(t, joined, nil)
		issuer.assertStarted(t, start, 0, 5*time.Minute)
	})
}

func TestRefreshFailureClasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(ctx context.Context) (*http.Response, error)
		want   RefreshFailure
		wait   time.Duration
	}{
		{"deadline", func(ctx context.Context) (*http.Response, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, RefreshFailure{Class: "timeout"}, 20 * time.Millisecond},
		{"network timeout", func(context.Context) (*http.Response, error) {
			return nil, &net.DNSError{Err: "timeout", IsTimeout: true}
		}, RefreshFailure{Class: "timeout"}, 0},
		{"refused connection", func(context.Context) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}, RefreshFailure{Class: "connection"}, 0},
		{"interrupted body", func(context.Context) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
		}, RefreshFailure{Class: "connection"}, 0},
		{"wrong address", func(context.Context) (*http.Response, error) {
			return keyResponse(http.StatusNotFound, ""), nil
		}, RefreshFailure{Class: "status", Status: http.StatusNotFound}, 0},
		{"not a key set", func(context.Context) (*http.Response, error) {
			return keyResponse(http.StatusOK, "<html>"), nil
		}, RefreshFailure{Class: "key_set"}, 0},
		{"oversized set", func(context.Context) (*http.Response, error) {
			return keyResponse(http.StatusOK, strings.Repeat(" ", maxJWKSBytes+1)), nil
		}, RefreshFailure{Class: "key_set"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				verifier, token, _ := refreshTimingFixture(t, func(string) refreshTransport {
					return func(req *http.Request) (*http.Response, error) { return tc.answer(req.Context()) }
				})
				observed, release := make(chan RefreshFailure, 2), make(chan struct{})
				defer close(release)
				verifier.ObserveRefreshFailures(func(failure RefreshFailure) {
					observed <- failure
					<-release
				})
				// The observer is still running when both calls return, so it holds
				// neither the waiting caller nor the lock.
				want := KeysUnavailableError{RetryAfter: 30 * time.Second}
				start := time.Now()
				assertRejected(t, verifier, token, want)
				if waited := time.Since(start); waited != tc.wait {
					t.Errorf("the caller waited %s, want %s", waited, tc.wait)
				}
				synctest.Wait()
				assertRejected(t, verifier, token, want)
				if len(observed) != 1 {
					t.Fatalf("%d failures reported, want 1", len(observed))
				}
				if got := <-observed; got != tc.want {
					t.Errorf("failure = %+v, want %+v", got, tc.want)
				}
			})
		})
	}
}

// fakeIssuer answers key requests inside a synctest bubble and records when
// each one started.
type fakeIssuer struct {
	answer func(request int, material string) (*http.Response, error)

	mu      sync.Mutex
	started []time.Time
}

// verifier returns a verifier with the default refresh limits and the bubble's
// clock, and a token that outlives every test.
func (f *fakeIssuer) verifier(t *testing.T, extra ...jose.JSONWebKey) (*Verifier, string) {
	t.Helper()
	key := newSigningKey(t, "key", jose.ES256)
	material := string(jwks(t, append(extra, key.jwk)...))
	verifier, err := New(Config{
		Issuer: "https://issuer.example", Audience: testAudience, JWKSURL: "https://issuer.example/keys",
		Algorithms: []string{"ES256"}, Claims: ClaimMapping{Tenant: "org_id"},
		Transport: refreshTransport(func(*http.Request) (*http.Response, error) {
			f.mu.Lock()
			f.started = append(f.started, time.Now())
			request := len(f.started)
			f.mu.Unlock()
			return f.answer(request, material)
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return verifier, sign(t, key, longLivedClaims())
}

func longLivedClaims() map[string]any {
	claims := claimsFor("https://issuer.example")
	claims["nbf"], claims["iat"], claims["exp"] = time.Now().Unix(), time.Now().Unix(), time.Now().Add(24*time.Hour).Unix()
	return claims
}

func (f *fakeIssuer) assertStarted(t *testing.T, start time.Time, want ...time.Duration) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	got := make([]time.Duration, len(f.started))
	for i, at := range f.started {
		got[i] = at.Sub(start)
	}
	if !slices.Equal(got, want) {
		t.Errorf("key requests started at %v, want %v", got, want)
	}
}

type refreshTransport func(*http.Request) (*http.Response, error)

func (transport refreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func keyResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func refreshTimingFixture(t *testing.T, newTransport func(string) refreshTransport) (*Verifier, string, func(time.Time)) {
	t.Helper()
	key := newSigningKey(t, "key", jose.ES256)
	config := Config{
		Issuer: "https://issuer.example", Audience: testAudience, JWKSURL: "https://issuer.example/keys",
		Algorithms: []string{"ES256"}, Claims: ClaimMapping{Tenant: "org_id"},
		RefreshTimeout: 20 * time.Millisecond, Transport: newTransport(string(jwks(t, key.jwk))),
	}
	verifier, setTime := fixtureVerifier(t, config)
	return verifier, sign(t, key, claimsFor(config.Issuer)), setTime
}

type refreshResult struct {
	principal Principal
	err       error
	finished  time.Time
}

func verifyAsync(ctx context.Context, verifier *Verifier, token string) <-chan refreshResult {
	result := make(chan refreshResult, 1)
	go func() {
		principal, err := verifier.Verify(ctx, token)
		result <- refreshResult{principal, err, time.Now()}
	}()
	return result
}

func assertRefreshResult(t *testing.T, results <-chan refreshResult, want error) time.Time {
	t.Helper()
	select {
	case result := <-results:
		if !errors.Is(result.err, want) {
			t.Errorf("verification returned %v, want %v", result.err, want)
		}
		if (result.principal == Principal{}) != (want != nil) {
			t.Error("verification returned an unexpected principal")
		}
		return result.finished
	default:
		t.Error("verification remained blocked")
		return time.Time{}
	}
}
