package ratelimit

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

func TestLimiterThrottling(t *testing.T) {
	const limit = 200 * 1024 // 200 KiB/s
	const size = 120 * 1024  // 120 KiB -> burst is 50 KiB, remaining 70 KiB takes ~350ms

	lim := New(limit)
	src := bytes.NewReader(make([]byte, size))
	var counted int
	r := lim.WrapReader(context.Background(), src, func(n int) {
		counted += n
	})

	start := time.Now()
	n, err := io.Copy(io.Discard, r)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("copy failed: %v", err)
	}
	if n != size || counted != size {
		t.Fatalf("got n=%d counted=%d, want %d", n, counted, size)
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("expected throttling (>=250ms), finished too fast in %v", elapsed)
	}
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("throttling took unexpectedly long: %v", elapsed)
	}
}

func TestLimiterDynamicUnlimit(t *testing.T) {
	lim := New(10 * 1024) // very slow: 10 KiB/s
	src := bytes.NewReader(make([]byte, 200*1024))
	r := lim.WrapReader(context.Background(), src, nil)

	go func() {
		time.Sleep(80 * time.Millisecond)
		lim.SetLimit(0) // remove limit dynamically
	}()

	start := time.Now()
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatalf("copy failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 600*time.Millisecond {
		t.Fatalf("dynamic unlimit did not wake reader promptly: %v", elapsed)
	}
}
