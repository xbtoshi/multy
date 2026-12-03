package llmcap

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Autumn-27/norma/llm"
)

// A gateway slot limit (vLLM MAX_NUM_SEQS) is a property of the physical
// server, so every provider instance pointing at the same gateway must share
// one semaphore. Separate semaphores per profile would let the planner and
// worker pools each believe they own the whole gateway.
var (
	sharedMu sync.Mutex
	shared   *Limiter
)

// Limiter is a shareable in-flight semaphore with telemetry.
type Limiter struct {
	sem      chan struct{}
	inFlight atomic.Int64
	peak     atomic.Int64
}

// NewLimiter builds a limiter for max concurrent calls. max <= 0 is unlimited.
func NewLimiter(max int) *Limiter {
	if max < 0 {
		max = 0
	}
	return &Limiter{sem: make(chan struct{}, max)}
}

// Capacity is the configured limit (0 = unlimited).
func (l *Limiter) Capacity() int { return cap(l.sem) }

// InFlight reports current held permits across all providers sharing it.
func (l *Limiter) InFlight() int { return int(l.inFlight.Load()) }

// Peak reports the high-water mark across all providers sharing it.
func (l *Limiter) Peak() int { return int(l.peak.Load()) }

// Wrap returns inner bounded by this limiter.
func (l *Limiter) Wrap(inner llm.Provider) llm.Provider {
	if cap(l.sem) == 0 {
		return inner
	}
	return &Provider{inner: inner, limiter: l}
}

func (l *Limiter) acquire(ctx context.Context) error {
	if cap(l.sem) == 0 {
		return nil
	}
	select {
	case l.sem <- struct{}{}:
		n := l.inFlight.Add(1)
		for {
			old := l.peak.Load()
			if n <= old || l.peak.CompareAndSwap(old, n) {
				break
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Limiter) release() {
	if cap(l.sem) == 0 {
		return
	}
	<-l.sem
	l.inFlight.Add(-1)
}

// SharedLimiter returns the process-wide limiter, configured on first use
// from ARTEX_LLM_MAX_INFLIGHT (0/unset = unlimited).
func SharedLimiter() *Limiter {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if shared == nil {
		shared = NewLimiter(configuredLimit())
	}
	return shared
}

// WrapShared is the server integration point: it wraps a physical provider
// with the process-wide gateway limiter. Every profile wrapped this way
// shares the same semaphore, which is what a single MAX_NUM_SEQS gateway
// requires.
func WrapShared(inner llm.Provider) llm.Provider {
	return SharedLimiter().Wrap(inner)
}

func configuredLimit() int {
	v := strings.TrimSpace(os.Getenv("ARTEX_LLM_MAX_INFLIGHT"))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// ResetSharedForTest clears the process-wide limiter (tests only).
func ResetSharedForTest() {
	sharedMu.Lock()
	shared = nil
	sharedMu.Unlock()
}
