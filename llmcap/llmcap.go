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

	"github.com/Autumn-27/norma/llm"
)

// Provider is an llm.Provider that limits concurrent in-flight calls through
// a Limiter. A Limiter may be shared by several Providers so that all profiles
// pointing at one gateway draw from the same slot budget.
type Provider struct {
	inner   llm.Provider
	limiter *Limiter
}

// New wraps inner with a private limiter capped at max concurrent calls.
// max <= 0 means unlimited (the wrapper becomes a pass-through). The caller
// retains ownership of inner.
func New(inner llm.Provider, max int) *Provider {
	return &Provider{inner: inner, limiter: NewLimiter(max)}
}

// InFlight reports the current number of held permits.
func (p *Provider) InFlight() int { return p.limiter.InFlight() }

// Peak reports the high-water mark of simultaneous in-flight calls.
func (p *Provider) Peak() int { return p.limiter.Peak() }

// Stream holds a permit for the entire lifetime of the returned iterator.
// The permit is released when the caller stops consuming (yield returns
// false), when the stream terminates, or when ctx is cancelled.
func (p *Provider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := p.limiter.acquire(ctx); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		defer p.limiter.release()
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
	if err := p.limiter.acquire(ctx); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	defer p.limiter.release()
	return p.inner.Complete(ctx, req)
}

var _ llm.Provider = (*Provider)(nil)
