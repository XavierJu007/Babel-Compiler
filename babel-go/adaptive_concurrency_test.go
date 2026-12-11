package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAdaptiveConcurrencyFIFOFairnessAndNoStarvation(t *testing.T) {
	lim := newAdaptiveConcurrencyLimiter(1, 1, 4)

	releaseFirst, ok := lim.TryAcquire()
	if !ok {
		t.Fatal("expected initial TryAcquire to succeed")
	}

	const waiters = 5
	entered := make(chan int, waiters)
	acquiredOrder := make(chan int, waiters)
	var wg sync.WaitGroup

	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			entered <- idx
			// Wait slightly in FIFO queue order by waiting until previous waiter is queued.
			rel, got := lim.Acquire(ctx)
			if !got {
				t.Errorf("waiter %d failed to acquire", idx)
				return
			}
			acquiredOrder <- idx
			rel()
		}(i)
		// Ensure deterministic enqueue order 0..waiters-1.
		<-entered
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if lim.Status()["waiters"].(int) == i+1 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if gotWaiters := lim.Status()["waiters"].(int); gotWaiters != i+1 {
			t.Fatalf("expected %d queued waiters, got %d", i+1, gotWaiters)
		}
	}

	if !lim.IsSaturated() {
		t.Fatal("expected limiter with queued waiters to report saturated")
	}
	if _, barged := lim.TryAcquire(); barged {
		t.Fatal("expected TryAcquire not to barge ahead of queued waiters")
	}

	releaseFirst()
	wg.Wait()
	close(acquiredOrder)

	idx := 0
	for got := range acquiredOrder {
		if got != idx {
			t.Fatalf("expected FIFO acquisition order %d, got %d", idx, got)
		}
		idx++
	}
	if idx != waiters {
		t.Fatalf("expected %d acquisitions, got %d", waiters, idx)
	}
	st := lim.Status()
	if st["in_flight"].(int) != 0 || st["waiters"].(int) != 0 {
		t.Fatalf("expected clean post-drain state, got %+v", st)
	}
}

func TestAdaptiveConcurrencyContextCancellationWaiterCleanup(t *testing.T) {
	lim := newAdaptiveConcurrencyLimiter(1, 1, 2)
	rel0, ok := lim.TryAcquire()
	if !ok {
		t.Fatal("expected initial slot")
	}

	// Queue W1 (head, canceled), W2 (middle, canceled), and W3 (survivor).
	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	ctx3, cancel3 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel3()

	w1Done := make(chan bool, 1)
	w2Done := make(chan bool, 1)
	w3Done := make(chan bool, 1)

	waitUntilWaiters := func(want int) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if lim.Status()["waiters"].(int) == want {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("timed out waiting for waiters=%d (got %v)", want, lim.Status()["waiters"])
	}

	go func() {
		rel, got := lim.Acquire(ctx1)
		if rel != nil {
			rel()
		}
		w1Done <- got
	}()
	waitUntilWaiters(1)

	go func() {
		rel, got := lim.Acquire(ctx2)
		if rel != nil {
			rel()
		}
		w2Done <- got
	}()
	waitUntilWaiters(2)

	go func() {
		rel, got := lim.Acquire(ctx3)
		if rel != nil {
			rel()
		}
		w3Done <- got
	}()
	waitUntilWaiters(3)

	// Trigger 429 pacing, then cancel head waiter W1 and middle waiter W2.
	// W3 must be promoted to head and still acquire once pacing + slot release finish.
	lim.RecordBackpressure(compilerErrRateLimit)
	cancel1()
	if got := <-w1Done; got {
		t.Fatal("expected canceled head waiter W1 to return false")
	}
	cancel2()
	if got := <-w2Done; got {
		t.Fatal("expected canceled middle waiter W2 to return false")
	}
	waitUntilWaiters(1)

	rel0()
	if got := <-w3Done; !got {
		t.Fatal("expected surviving waiter W3 to acquire after W1/W2 canceled and slot released")
	}
	st := lim.Status()
	if st["in_flight"].(int) != 0 || st["waiters"].(int) != 0 {
		t.Fatalf("expected 0 in_flight and 0 waiters after cleanup, got %+v", st)
	}
}

func TestAdaptiveConcurrencyInflightGaugeNoLeakOnPanicAndDoubleRelease(t *testing.T) {
	lim := newAdaptiveConcurrencyLimiter(1, 2, 4)

	// Double release must only decrement once.
	relA, ok := lim.TryAcquire()
	if !ok {
		t.Fatal("expected TryAcquire A")
	}
	relB, ok := lim.TryAcquire()
	if !ok {
		t.Fatal("expected TryAcquire B")
	}
	relA()
	relA()
	if got := lim.Status()["in_flight"].(int); got != 1 {
		t.Fatalf("expected in_flight=1 after double-release of A while B held, got %d", got)
	}

	// Panic inside deferred release must not leak in_flight or block waiters.
	func() {
		defer func() { _ = recover() }()
		defer relB()
		panic("simulated worker panic")
	}()
	if got := lim.Status()["in_flight"].(int); got != 0 {
		t.Fatalf("expected in_flight=0 after panic + defer release, got %d", got)
	}

	// Non-error / canceled kinds must not shrink window or increment backpressure_total.
	lim.Configure(1, 4, 8)
	lim.RecordBackpressure(compilerErrNone)
	lim.RecordBackpressure(compilerErrCanceled)
	st := lim.Status()
	if st["limit"].(int) != 4 || st["backpressure_total"].(uint64) != 0 {
		t.Fatalf("expected no-op backpressure for none/canceled, got %+v", st)
	}
}

func TestAdaptiveConcurrencyBurstStressRace(t *testing.T) {
	lim := newAdaptiveConcurrencyLimiter(1, 4, 16)
	var active atomic.Int32
	var maxActive atomic.Int32
	var acquiredCount atomic.Int64

	const workers = 64
	const iters = 30
	var wg sync.WaitGroup
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iters; j++ {
				if (id+j)%5 == 0 {
					if rel, ok := lim.TryAcquire(); ok {
						acquiredCount.Add(1)
						cur := active.Add(1)
						for {
							prev := maxActive.Load()
							if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
								break
							}
						}
						time.Sleep(100 * time.Microsecond)
						active.Add(-1)
						rel()
						lim.RecordSuccess(25 * time.Millisecond)
					}
					continue
				}

				timeout := 15 * time.Millisecond
				if (id+j)%7 == 0 {
					timeout = 1 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				rel, ok := lim.Acquire(ctx)
				cancel()
				if ok {
					acquiredCount.Add(1)
					cur := active.Add(1)
					for {
						prev := maxActive.Load()
						if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
							break
						}
					}
					if (id+j)%11 == 0 {
						lim.RecordBackpressure(compilerErrTimeout)
					} else {
						lim.RecordSuccess(10 * time.Millisecond)
					}
					time.Sleep(150 * time.Microsecond)
					active.Add(-1)
					rel()
				}
				if j%15 == 0 && id%8 == 0 {
					_ = lim.IsSaturated()
					_ = lim.Limit()
					_ = lim.MaxLimit()
					_ = lim.Status()
				}
			}
		}(i)
	}
	wg.Wait()

	if acquiredCount.Load() == 0 {
		t.Fatal("expected burst stress test to acquire slots")
	}
	if maxActive.Load() > 16 {
		t.Fatalf("active concurrency exceeded maxLimit=16: maxActive=%d", maxActive.Load())
	}
	st := lim.Status()
	if st["in_flight"].(int) != 0 || st["waiters"].(int) != 0 {
		t.Fatalf("expected zero leaked in_flight/waiters after burst, got %+v", st)
	}
}

func TestAdaptiveConcurrency429PacingDoesNotDeadlockQueuedWaiter(t *testing.T) {
	lim := newAdaptiveConcurrencyLimiter(1, 1, 2)

	rel0, ok := lim.TryAcquire()
	if !ok {
		t.Fatal("expected initial TryAcquire to succeed")
	}

	waitUntilWaiters := func(want int) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if lim.Status()["waiters"].(int) == want {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("timed out waiting for waiters=%d, got %v", want, lim.Status()["waiters"])
	}

	// Queue waiters with no context deadline (Waiter 1 blocks on <-w.ch while inFlight==1 and pacingUntil is zero).
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()

	w1Done := make(chan bool, 1)
	w2Done := make(chan bool, 1)

	go func() {
		rel, got := lim.Acquire(ctx1)
		if rel != nil {
			rel()
		}
		w1Done <- got
	}()
	waitUntilWaiters(1)

	go func() {
		rel, got := lim.Acquire(ctx2)
		if rel != nil {
			rel()
		}
		w2Done <- got
	}()
	waitUntilWaiters(2)

	// Simulate in-flight request hitting HTTP 429, setting pacingUntil (250ms), and releasing slot (inFlight -> 0).
	lim.RecordBackpressure(compilerErrRateLimit)
	rel0()

	select {
	case got := <-w1Done:
		if !got {
			t.Fatal("expected waiter 1 to acquire after 429 pacing elapsed")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("deadlock: waiter 1 with no deadline did not wake after 429 pacing + releaseSlot (status=%+v)", lim.Status())
	}

	select {
	case got := <-w2Done:
		if !got {
			t.Fatal("expected waiter 2 to acquire after waiter 1 released")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("deadlock: waiter 2 did not wake after waiter 1 released (status=%+v)", lim.Status())
	}

	st := lim.Status()
	if st["in_flight"].(int) != 0 || st["waiters"].(int) != 0 {
		t.Fatalf("expected clean drained state, got %+v", st)
	}
}

func BenchmarkAdaptiveConcurrencyFastPathAcquireRelease(b *testing.B) {
	lim := newAdaptiveConcurrencyLimiter(1, 16, 32)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rel, ok := lim.Acquire(ctx)
		if !ok {
			b.Fatal("acquire failed")
		}
		rel()
	}
}

func BenchmarkAdaptiveConcurrencyContendedAcquireRelease(b *testing.B) {
	lim := newAdaptiveConcurrencyLimiter(1, 4, 8)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rel, ok := lim.Acquire(ctx)
			if !ok {
				b.Fatal("acquire failed")
			}
			rel()
		}
	})
}

func Test429RetryAfterAndTimeoutStatusClassification(t *testing.T) {
	t.Run("parseRetryAfterHeader parses seconds HTTP-date and clamps max", func(t *testing.T) {
		now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
		if got := parseRetryAfterHeader("7", now); got != 7*time.Second {
			t.Fatalf("got %v, want 7s", got)
		}
		httpDate := now.Add(9 * time.Second).Format(http.TimeFormat)
		if got := parseRetryAfterHeader(httpDate, now); got != 9*time.Second {
			t.Fatalf("got %v, want 9s", got)
		}
		if got := parseRetryAfterHeader("9999", now); got != maxRetryAfterBackoff {
			t.Fatalf("got %v, want %v", got, maxRetryAfterBackoff)
		}
		if got := parseRetryAfterHeader("-3", now); got != 0 {
			t.Fatalf("got %v, want 0", got)
		}
	})

	t.Run("callLLMContextLimit and callLLMStreamContext propagate Retry-After to limiter", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "6")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("rate limited"))
		}))
		defer srv.Close()

		p := Profile{Name: "p", APIKey: "k", BaseURL: srv.URL, Model: "m"}

		_, err := callLLMContextLimit(context.Background(), p, "sys", "usr", 0, 64)
		var apiErr *upstreamAPIError
		if !errors.As(err, &apiErr) || apiErr.RetryAfter != 6*time.Second {
			t.Fatalf("sync callLLMContextLimit expected RetryAfter=6s, got err=%v apiErr=%+v", err, apiErr)
		}

		_, _, streamErr := callLLMStreamContext(context.Background(), p, "sys", "usr", 0, 64, nil)
		var streamAPIErr *upstreamAPIError
		if !errors.As(streamErr, &streamAPIErr) || streamAPIErr.RetryAfter != 6*time.Second {
			t.Fatalf("stream callLLMStreamContext expected RetryAfter=6s, got err=%v apiErr=%+v", streamErr, streamAPIErr)
		}

		lim := newAdaptiveConcurrencyLimiter(1, 2, 4)
		lim.RecordBackpressureWithError(compilerErrRateLimit, err)
		pacingMS := lim.Status()["pacing_ms"].(int64)
		if pacingMS < 4500 || pacingMS > 6100 {
			t.Fatalf("expected Retry-After=6s honored beyond 4s cap, got pacing_ms=%d", pacingMS)
		}
	})

	t.Run("HTTP 408 and 504 classify as compilerErrTimeout even when wrapped in ValidationError", func(t *testing.T) {
		for _, code := range []int{http.StatusRequestTimeout, http.StatusGatewayTimeout} {
			apiErr := &upstreamAPIError{StatusCode: code, TargetURL: "https://example.invalid/v1", SafeBody: "timeout"}
			if got := classifyCompilerError(apiErr, nil); got != compilerErrTimeout {
				t.Fatalf("direct status %d classified as %v; want compilerErrTimeout", code, got)
			}
			valErr := &ValidationError{Validation: newValidation("error", "llm_compare", apiErr.Error())}
			if got := classifyCompilerError(valErr, nil); got != compilerErrTimeout {
				t.Fatalf("wrapped ValidationError status %d classified as %v; want compilerErrTimeout", code, got)
			}
		}
	})
}
