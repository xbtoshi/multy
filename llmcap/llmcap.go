// Package llmcap bounds the number of in-flight requests to a physical LLM
// provider. It exists because a local inference gateway (e.g. vLLM with
// MAX_NUM_SEQS=2) has a hard slot limit that rate limiters cannot express:
// ARTEX's RatePerSecond/RatePerMinute are token buckets, which do not cap
// simultaneously open streams.
//
// The decorator wraps a physical llm.Provider and is shared by every agent
// bound to that profile (planner, workers, verifier, chat). It must wrap the
// physical provider, not the logical task runtime: retries, failover and
// rotation multiply logical calls into more physical requests, so the cap
// belongs at the bottom of the stack.
package llmcap

import (
	"context"
	"iter"
	"sync/atomic"

	"github.com/Autumn-27/norma/llm"
)

// Provider is an llm.Provider that limits concurrent in-flight calls.
type Provider struct {
	inner llm.Provider
	sem   chan struct{}
	// inFlight and peak are exposed for tests and telemetry.
	inFlight atomic.Int64
	peak     atomic.Int64
}

// New wraps inner with a cap of max concurrent calls. max <= 0 means
// unlimited (the wrapper becomes a pass-through). The caller retains
// ownership of inner.
func New(inner llm.Provider, max int) *Provider {
	if max < 0 {
		max = 0
	}
	return &Provider{inner: inner, sem: make(chan struct{}, max)}
}

// InFlight reports the current number of held permits.
func (p *Provider) InFlight() int { return int(p.inFlight.Load()) }

// Peak reports the high-water mark of simultaneous in-flight calls.
func (p *Provider) Peak() int { return int(p.peak.Load()) }

func (p *Provider) acquire(ctx context.Context) error {
	if cap(p.sem) == 0 {
		return nil
	}
	select {
	case p.sem <- struct{}{}:
		n := p.inFlight.Add(1)
		for {
			old := p.peak.Load()
			if n <= old || p.peak.CompareAndSwap(old, n) {
				break
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Provider) release() {
	if cap(p.sem) == 0 {
		return
	}
	<-p.sem
	p.inFlight.Add(-1)
}

// Stream holds a permit for the entire lifetime of the returned iterator.
// The permit is released when the caller stops consuming (yield returns
// false), when the stream terminates, or when ctx is cancelled.
func (p *Provider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := p.acquire(ctx); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		defer p.release()
		for ev, err := range p.inner.Stream(ctx, req) {
			if !yield(ev, err) {
				return
			}
			if err != nil {
				return
			}
		}
	}
}

// Complete holds a permit for the whole request.
func (p *Provider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if err := p.acquire(ctx); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	defer p.release()
	return p.inner.Complete(ctx, req)
}

var _ llm.Provider = (*Provider)(nil)
