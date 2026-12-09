package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"sync"
	"time"
)

// upstreamAPIError preserves HTTP status codes from compiler/auditor APIs while
// keeping the exact legacy error message text expected by callers and UI tests.
type upstreamAPIError struct {
	StatusCode int
	TargetURL  string
	SafeBody   string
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
			!strings.HasPrefix(trimmed, "阅读器响应格式错误:") {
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
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return compilerErrTimeout
	}
	return compilerErrHardFailure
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
	notify              chan struct{}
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
		notify:    make(chan struct{}),
	}
}

func (l *adaptiveConcurrencyLimiter) broadcastLocked() {
	if l.notify != nil {
		close(l.notify)
	}
	l.notify = make(chan struct{})
}

func (l *adaptiveConcurrencyLimiter) limitLocked() int {
	return clampInt(int(math.Floor(l.window)), l.minLimit, l.maxLimit)
}

func (l *adaptiveConcurrencyLimiter) Limit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limitLocked()
}

func (l *adaptiveConcurrencyLimiter) MaxLimit() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.maxLimit
}

func (l *adaptiveConcurrencyLimiter) IsSaturated() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inFlight >= l.limitLocked() || time.Now().Before(l.pacingUntil)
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
	l.broadcastLocked()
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
	l.broadcastLocked()
	l.mu.Unlock()
}

func (l *adaptiveConcurrencyLimiter) makeReleaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			if l.inFlight > 0 {
				l.inFlight--
			}
			l.broadcastLocked()
			l.mu.Unlock()
		})
	}
}

func (l *adaptiveConcurrencyLimiter) TryAcquire() (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Now().Before(l.pacingUntil) {
		return nil, false
	}
	if l.inFlight >= l.limitLocked() {
		return nil, false
	}
	l.inFlight++
	return l.makeReleaseFunc(), true
}

func (l *adaptiveConcurrencyLimiter) Acquire(ctx context.Context) (func(), bool) {
	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, false
		}
		l.mu.Lock()
		now := time.Now()
		waitDur := time.Duration(0)
		if now.Before(l.pacingUntil) {
			waitDur = l.pacingUntil.Sub(now)
		} else if l.inFlight < l.limitLocked() {
			l.inFlight++
			l.mu.Unlock()
			return l.makeReleaseFunc(), true
		}
		ch := l.notify
		l.mu.Unlock()

		if waitDur > 0 {
			timer := time.NewTimer(waitDur)
			var done <-chan struct{}
			if ctx != nil {
				done = ctx.Done()
			}
			select {
			case <-done:
				timer.Stop()
				return nil, false
			case <-timer.C:
			case <-ch:
				timer.Stop()
			}
			continue
		}

		var done <-chan struct{}
		if ctx != nil {
			done = ctx.Done()
		}
		select {
		case <-done:
			return nil, false
		case <-ch:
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
		l.broadcastLocked()
	}
}

func (l *adaptiveConcurrencyLimiter) RecordBackpressure(kind compilerErrorKind) {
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
		"baseline_ms":           l.baselineRTT.Milliseconds(),
		"backpressure_total":    l.backpressureTotal,
		"rate_limit_total":      l.rateLimitTotal,
		"queue_inflation_total": l.queueInflationTotal,
		"pacing_ms":             pacingMS,
	}
}
