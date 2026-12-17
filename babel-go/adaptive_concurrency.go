package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const maxRetryAfterBackoff = 60 * time.Second

// upstreamAPIError preserves HTTP status codes from compiler/auditor APIs while
// keeping the exact legacy error message text expected by callers and UI tests.
type upstreamAPIError struct {
	StatusCode int
	TargetURL  string
	SafeBody   string
	RetryAfter time.Duration
}

func parseRetryAfterHeader(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0
		}
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(raw); err == nil {
		d = t.Sub(now)
		if d <= 0 {
			return 0
		}
	} else {
		return 0
	}
	if d > maxRetryAfterBackoff {
		d = maxRetryAfterBackoff
	}
	return d
}

func (e *upstreamAPIError) Error() string {
	return fmt.Sprintf("上游 API 错误 (%d)\n请求地址: %s\n响应: %s", e.StatusCode, e.TargetURL, e.SafeBody)
}

type compilerErrorKind int

const (
	compilerErrNone compilerErrorKind = iota
	compilerErrRateLimit
	compilerErrOverloaded
	compilerErrTimeout
	compilerErrHardFailure
	compilerErrValidation
	compilerErrModelFormat
	compilerErrMeasurement
	compilerErrCanceled
)

func isAuditFormatValidationError(v ValidationResult) bool {
	if v.Status != "error" || len(v.Issues) == 0 {
		return false
	}
	for _, issue := range v.Issues {
		trimmed := strings.TrimSpace(issue)
		if !strings.HasPrefix(trimmed, "审计响应格式错误:") &&
			!strings.HasPrefix(trimmed, "盲读响应格式错误:") &&
			!strings.HasPrefix(trimmed, "阅读器响应格式错误:") &&
			!strings.HasPrefix(trimmed, "独立阅读响应格式错误:") &&
			!strings.HasPrefix(trimmed, "独立阅读对照响应格式错误:") {
			return false
		}
	}
	return true
}

func classifyCompilerError(err error, ctxErr error) compilerErrorKind {
	if ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return compilerErrTimeout
		}
		return compilerErrCanceled
	}
	if err == nil {
		return compilerErrNone
	}
	var measurementErr *TokenMeasurementError
	if errors.As(err, &measurementErr) {
		return compilerErrMeasurement
	}
	var validationErr *ValidationError
	if errors.As(err, &validationErr) {
		if validationErr.Validation.Status == "failed" {
			return compilerErrValidation
		}
		if isAuditFormatValidationError(validationErr.Validation) {
			return compilerErrModelFormat
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errProxyCompileQueueTimeout) {
		return compilerErrTimeout
	}
	if errors.Is(err, context.Canceled) {
		return compilerErrCanceled
	}
	var apiErr *upstreamAPIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 429:
			return compilerErrRateLimit
		case 503, 529:
			return compilerErrOverloaded
		case 408, 504:
			return compilerErrTimeout
		default:
			return compilerErrHardFailure
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return compilerErrTimeout
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "上游 api 错误 (429)") || strings.Contains(msg, "too many requests") || strings.Contains(msg, "rate limit") {
		return compilerErrRateLimit
	}
	if strings.Contains(msg, "上游 api 错误 (503)") || strings.Contains(msg, "上游 api 错误 (529)") || strings.Contains(msg, "overloaded") {
		return compilerErrOverloaded
	}
	if strings.Contains(msg, "上游 api 错误 (408)") || strings.Contains(msg, "上游 api 错误 (504)") ||
		strings.Contains(msg, "request timeout") || strings.Contains(msg, "gateway timeout") ||
		strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return compilerErrTimeout
	}
	return compilerErrHardFailure
}

type concurrencyWaiter struct {
	ch      chan struct{}
	prev    *concurrencyWaiter
	next    *concurrencyWaiter
	inQueue bool
}

var concurrencyWaiterPool = sync.Pool{
	New: func() any {
		return &concurrencyWaiter{ch: make(chan struct{}, 1)}
	},
}

func acquireConcurrencyWaiter() *concurrencyWaiter {
	w := concurrencyWaiterPool.Get().(*concurrencyWaiter)
	select {
	case <-w.ch:
	default:
	}
	return w
}

func releaseConcurrencyWaiter(w *concurrencyWaiter) {
	if w == nil {
		return
	}
	w.prev = nil
	w.next = nil
	w.inQueue = false
	select {
	case <-w.ch:
	default:
	}
	concurrencyWaiterPool.Put(w)
}

type limiterLease struct {
	limiter  *adaptiveConcurrencyLimiter
	released atomic.Bool
}

func (lease *limiterLease) release() {
	if lease.released.CompareAndSwap(false, true) {
		lease.limiter.releaseSlot()
	}
}

// adaptiveConcurrencyLimiter implements an AIMD + queueing-delay adaptive window
// so high-concurrency backends (cloud APIs, multi-GPU vLLM/SGLang) scale up smoothly
// while congested or rate-limited backends contract gracefully without static hard caps.
type adaptiveConcurrencyLimiter struct {
	mu                  sync.Mutex
	minLimit            int
	initLimit           int
	maxLimit            int
	window              float64
	inFlight            int
	baselineRTT         time.Duration
	healthySamples      uint64
	backpressureTotal   uint64
	rateLimitTotal      uint64
	queueInflationTotal uint64
	pacingUntil         time.Time
	consecutive429      int
	waitHead            *concurrencyWaiter
	waitTail            *concurrencyWaiter
	waitersCount        int
}

func newAdaptiveConcurrencyLimiter(minLimit, initLimit, maxLimit int) *adaptiveConcurrencyLimiter {
	if minLimit < 1 {
		minLimit = 1
	}
	if maxLimit < minLimit {
		maxLimit = minLimit
	}
	initLimit = clampInt(initLimit, minLimit, maxLimit)
	return &adaptiveConcurrencyLimiter{
		minLimit:  minLimit,
		initLimit: initLimit,
		maxLimit:  maxLimit,
		window:    float64(initLimit),
	}
}

func (l *adaptiveConcurrencyLimiter) enqueueWaiterLocked(w *concurrencyWaiter) {
	w.prev = l.waitTail
	w.next = nil
	w.inQueue = true
	if l.waitTail != nil {
		l.waitTail.next = w
	} else {
		l.waitHead = w
	}
	l.waitTail = w
	l.waitersCount++
}

func (l *adaptiveConcurrencyLimiter) removeWaiterLocked(w *concurrencyWaiter) bool {
	if !w.inQueue {
		return false
	}
	wasHead := l.waitHead == w
	if w.prev != nil {
		w.prev.next = w.next
	} else {
		l.waitHead = w.next
	}
	if w.next != nil {
		w.next.prev = w.prev
	} else {
		l.waitTail = w.prev
	}
	w.prev = nil
	w.next = nil
	w.inQueue = false
	if l.waitersCount > 0 {
		l.waitersCount--
	}
	return wasHead
}

func (l *adaptiveConcurrencyLimiter) signalHeadLocked() {
	if l.waitHead != nil {
		select {
		case l.waitHead.ch <- struct{}{}:
		default:
		}
	}
}

func (l *adaptiveConcurrencyLimiter) wakeNextLocked() {
	if l.waitHead == nil {
		return
	}
	if l.inFlight < l.limitLocked() {
		l.signalHeadLocked()
	}
}

func (l *adaptiveConcurrencyLimiter) limitLocked() int {
	minL := l.minLimit
	if minL < 1 {
		minL = 1
	}
	maxL := l.maxLimit
	if maxL < minL {
		maxL = minL
	}
	return clampInt(int(math.Floor(l.window)), minL, maxL)
}

func (l *adaptiveConcurrencyLimiter) Limit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limitLocked()
}

func (l *adaptiveConcurrencyLimiter) MaxLimit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxLimit < 1 {
		return 1
	}
	return l.maxLimit
}

func (l *adaptiveConcurrencyLimiter) IsSaturated() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.waitersCount > 0 || l.inFlight >= l.limitLocked() || time.Now().Before(l.pacingUntil)
}

func (l *adaptiveConcurrencyLimiter) Configure(minLimit, initLimit, maxLimit int) {
	if minLimit < 1 {
		minLimit = 1
	}
	if maxLimit < minLimit {
		maxLimit = minLimit
	}
	initLimit = clampInt(initLimit, minLimit, maxLimit)
	l.mu.Lock()
	l.minLimit = minLimit
	l.initLimit = initLimit
	l.maxLimit = maxLimit
	l.window = float64(initLimit)
	l.baselineRTT = 0
	l.healthySamples = 0
	l.pacingUntil = time.Time{}
	l.consecutive429 = 0
	l.wakeNextLocked()
	l.mu.Unlock()
}

func (l *adaptiveConcurrencyLimiter) Reset() {
	l.mu.Lock()
	l.window = float64(l.initLimit)
	l.baselineRTT = 0
	l.healthySamples = 0
	l.backpressureTotal = 0
	l.rateLimitTotal = 0
	l.queueInflationTotal = 0
	l.pacingUntil = time.Time{}
	l.consecutive429 = 0
	l.wakeNextLocked()
	l.mu.Unlock()
}

func (l *adaptiveConcurrencyLimiter) releaseSlot() {
	l.mu.Lock()
	if l.inFlight > 0 {
		l.inFlight--
	}
	l.wakeNextLocked()
	l.mu.Unlock()
}

func (l *adaptiveConcurrencyLimiter) makeReleaseFunc() func() {
	lease := &limiterLease{limiter: l}
	return lease.release
}

func (l *adaptiveConcurrencyLimiter) TryAcquire() (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waitersCount > 0 || time.Now().Before(l.pacingUntil) || l.inFlight >= l.limitLocked() {
		return nil, false
	}
	l.inFlight++
	return l.makeReleaseFunc(), true
}

func (l *adaptiveConcurrencyLimiter) Acquire(ctx context.Context) (func(), bool) {
	if ctx != nil && ctx.Err() != nil {
		return nil, false
	}
	l.mu.Lock()
	if l.waitersCount == 0 && !time.Now().Before(l.pacingUntil) && l.inFlight < l.limitLocked() {
		l.inFlight++
		l.mu.Unlock()
		return l.makeReleaseFunc(), true
	}
	w := acquireConcurrencyWaiter()
	l.enqueueWaiterLocked(w)
	l.mu.Unlock()

	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		releaseConcurrencyWaiter(w)
	}()

	cancelWait := func() (func(), bool) {
		l.mu.Lock()
		wasHead := l.removeWaiterLocked(w)
		if wasHead {
			l.signalHeadLocked()
		} else {
			l.wakeNextLocked()
		}
		l.mu.Unlock()
		return nil, false
	}

	for {
		if ctx != nil && ctx.Err() != nil {
			return cancelWait()
		}
		l.mu.Lock()
		now := time.Now()
		if l.waitHead == w && !now.Before(l.pacingUntil) && l.inFlight < l.limitLocked() {
			l.removeWaiterLocked(w)
			l.inFlight++
			l.wakeNextLocked()
			l.mu.Unlock()
			return l.makeReleaseFunc(), true
		}
		var waitDur time.Duration
		if l.waitHead == w && now.Before(l.pacingUntil) {
			waitDur = l.pacingUntil.Sub(now)
		}
		l.mu.Unlock()

		if waitDur > 0 {
			if timer == nil {
				timer = time.NewTimer(waitDur)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(waitDur)
			}
			select {
			case <-done:
				return cancelWait()
			case <-timer.C:
			case <-w.ch:
			}
			continue
		}

		select {
		case <-done:
			return cancelWait()
		case <-w.ch:
		}
	}
}

func (l *adaptiveConcurrencyLimiter) RecordSuccess(elapsed time.Duration) {
	if elapsed < 0 {
		elapsed = 0
	}
	sampleRTT := elapsed
	if sampleRTT < 50*time.Millisecond {
		sampleRTT = 50 * time.Millisecond
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.consecutive429 = 0
	l.healthySamples++
	if l.baselineRTT == 0 || sampleRTT < l.baselineRTT {
		l.baselineRTT = sampleRTT
	} else if l.healthySamples%32 == 0 {
		// Slowly relax baseline upward so long-running sessions adapt to heavier prompt mixes.
		l.baselineRTT += (sampleRTT - l.baselineRTT) / 8
	}

	prevLimit := l.limitLocked()
	queueThreshold := l.baselineRTT * 4
	if queueThreshold < 8*time.Second {
		queueThreshold = 8 * time.Second
	}
	if l.inFlight >= prevLimit-1 && elapsed > queueThreshold {
		l.window = math.Max(float64(l.minLimit), l.window*0.85)
		l.queueInflationTotal++
	} else {
		l.window = math.Min(float64(l.maxLimit), l.window+0.5)
	}
	if l.limitLocked() > prevLimit {
		l.wakeNextLocked()
	}
}

func extractRetryAfter(err error) time.Duration {
	var apiErr *upstreamAPIError
	if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
		return apiErr.RetryAfter
	}
	return 0
}

func (l *adaptiveConcurrencyLimiter) RecordBackpressure(kind compilerErrorKind) {
	l.RecordBackpressureWithError(kind, nil)
}

func (l *adaptiveConcurrencyLimiter) RecordBackpressureWithError(kind compilerErrorKind, err error) {
	if kind == compilerErrNone || kind == compilerErrCanceled {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.backpressureTotal++
	l.window = math.Max(float64(l.minLimit), l.window*0.5)
	if kind == compilerErrRateLimit {
		l.rateLimitTotal++
		l.consecutive429++
		shift := l.consecutive429 - 1
		if shift > 4 {
			shift = 4
		}
		backoff := (250 * time.Millisecond) << shift
		if backoff > 4*time.Second {
			backoff = 4 * time.Second
		}
		if retryAfter := extractRetryAfter(err); retryAfter > backoff {
			backoff = retryAfter
		}
		if backoff > maxRetryAfterBackoff {
			backoff = maxRetryAfterBackoff
		}
		until := time.Now().Add(backoff)
		if until.After(l.pacingUntil) {
			l.pacingUntil = until
		}
	}
}

func (l *adaptiveConcurrencyLimiter) Status() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	pacingMS := int64(0)
	if rem := time.Until(l.pacingUntil); rem > 0 {
		pacingMS = rem.Milliseconds()
	}
	return map[string]any{
		"in_flight":             l.inFlight,
		"limit":                 l.limitLocked(),
		"min_limit":             l.minLimit,
		"max_limit":             l.maxLimit,
		"waiters":               l.waitersCount,
		"baseline_ms":           l.baselineRTT.Milliseconds(),
		"backpressure_total":    l.backpressureTotal,
		"rate_limit_total":      l.rateLimitTotal,
		"queue_inflation_total": l.queueInflationTotal,
		"pacing_ms":             pacingMS,
	}
}
