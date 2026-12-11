package ratelimit

import (
	"context"
	"io"
	"sync"
	"time"
)

// Limiter is a dynamic, thread-safe global token bucket bandwidth limiter.
// A rate <= 0 means unlimited.
type Limiter struct {
	mu       sync.Mutex
	rate     float64 // bytes per second; 0 = unlimited
	burst    float64
	tokens   float64
	lastTime time.Time
	notifyCh chan struct{}
}

// New creates a new Limiter with the given bytes/sec limit (0 = unlimited).
func New(bytesPerSec int64) *Limiter {
	l := &Limiter{
		lastTime: time.Now(),
		notifyCh: make(chan struct{}),
	}
	l.SetLimit(bytesPerSec)
	return l
}

// SetLimit updates the global rate limit dynamically. Wakes waiting readers immediately.
func (l *Limiter) SetLimit(bytesPerSec int64) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	l.refillLocked(now)

	if bytesPerSec <= 0 {
		l.rate = 0
		l.burst = 0
		l.tokens = 0
	} else {
		l.rate = float64(bytesPerSec)
		// Burst of 250ms of traffic (clamped between 16 KiB and 2 MiB) for smooth throttling.
		burst := l.rate * 0.25
		if burst < 16*1024 {
			burst = 16 * 1024
		}
		if burst > 2*1024*1024 {
			burst = 2 * 1024 * 1024
		}
		l.burst = burst
		if l.tokens > l.burst {
			l.tokens = l.burst
		}
	}
	l.lastTime = now
	close(l.notifyCh)
	l.notifyCh = make(chan struct{})
}

// Limit returns the current bytes/sec limit (0 = unlimited).
func (l *Limiter) Limit() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return int64(l.rate)
}

func (l *Limiter) refillLocked(now time.Time) {
	if l.rate <= 0 {
		return
	}
	elapsed := now.Sub(l.lastTime).Seconds()
	if elapsed > 0 {
		l.tokens += elapsed * l.rate
		if l.tokens > l.burst {
			l.tokens = l.burst
		}
		l.lastTime = now
	}
}

// Wait blocks until n bytes are allowed or ctx is cancelled.
// For chunks larger than burst, it drains in burst-sized increments so cancellation
// and live rate updates stay responsive.
func (l *Limiter) Wait(ctx context.Context, n int) error {
	if n <= 0 {
		return nil
	}
	remaining := float64(n)
	for remaining > 0 {
		l.mu.Lock()
		if l.rate <= 0 {
			l.mu.Unlock()
			return nil
		}
		now := time.Now()
		l.refillLocked(now)

		take := remaining
		if take > l.burst {
			take = l.burst
		}

		if l.tokens >= take {
			l.tokens -= take
			remaining -= take
			l.mu.Unlock()
			continue
		}

		deficit := take - l.tokens
		waitDur := time.Duration(deficit / l.rate * float64(time.Second))
		if waitDur < time.Millisecond {
			waitDur = time.Millisecond
		}
		ch := l.notifyCh
		l.mu.Unlock()

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-ch:
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}

// Reader wraps an io.Reader with rate limiting and optional byte counting callback.
type Reader struct {
	ctx     context.Context
	r       io.Reader
	limiter *Limiter
	onRead  func(n int)
}

// WrapReader returns a rate-limited io.Reader.
func (l *Limiter) WrapReader(ctx context.Context, r io.Reader, onRead func(n int)) *Reader {
	return &Reader{
		ctx:     ctx,
		r:       r,
		limiter: l,
		onRead:  onRead,
	}
}

func (rr *Reader) Read(p []byte) (int, error) {
	if err := rr.ctx.Err(); err != nil {
		return 0, err
	}

	// Cap read chunk size when throttled so progress updates remain smooth even at low limits.
	buf := p
	if limit := rr.limiter.Limit(); limit > 0 {
		maxChunk := int(limit / 4)
		if maxChunk < 4096 {
			maxChunk = 4096
		}
		if maxChunk < len(buf) {
			buf = p[:maxChunk]
		}
	}

	n, err := rr.r.Read(buf)
	if n > 0 {
		if waitErr := rr.limiter.Wait(rr.ctx, n); waitErr != nil {
			return n, waitErr
		}
		if rr.onRead != nil {
			rr.onRead(n)
		}
	}
	return n, err
}
