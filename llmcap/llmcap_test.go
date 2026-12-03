package llmcap

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// slowProvider is a scripted llm.Provider. Each Stream call increments an
// active counter, waits on a gate (or ctx), then decrements. The peak active
// count is what llmcap must bound.
type slowProvider struct {
	active atomic.Int64
	peak   atomic.Int64
	gate   chan struct{} // if non-nil, each call blocks here until closed
	delay  time.Duration
}

func (p *slowProvider) enter() func() {
	n := p.active.Add(1)
	for {
		old := p.peak.Load()
		if n <= old || p.peak.CompareAndSwap(old, n) {
			break
		}
	}
	return func() { p.active.Add(-1) }
}

func (p *slowProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		leave := p.enter()
		defer leave()
		if p.delay > 0 {
			select {
			case <-time.After(p.delay):
			case <-ctx.Done():
				yield(llm.StreamEvent{}, ctx.Err())
				return
			}
		}
		if p.gate != nil {
			select {
			case <-p.gate:
			case <-ctx.Done():
				yield(llm.StreamEvent{}, ctx.Err())
				return
			}
		}
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "hi"}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil)
	}
}

func (p *slowProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	leave := p.enter()
	defer leave()
	if p.delay > 0 {
		select {
		case <-time.After(p.delay):
		case <-ctx.Done():
			return llm.Message{}, "", llm.Usage{}, ctx.Err()
		}
	}
	return llm.Message{}, "end_turn", llm.Usage{}, nil
}

func TestCapBoundsConcurrentStreams(t *testing.T) {
	const cap = 2
	const callers = 12
	inner := &slowProvider{delay: 30 * time.Millisecond}
	p := New(inner, cap)

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, err := range p.Stream(context.Background(), llm.CompletionRequest{}) {
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()

	if got := inner.peak.Load(); got > cap {
		t.Fatalf("provider saw %d concurrent streams, cap %d", got, cap)
	}
	if got := inner.peak.Load(); got < 2 {
		t.Fatalf("expected the cap to be exercised, peak=%d", got)
	}
	if got := p.InFlight(); got != 0 {
		t.Fatalf("permits leaked: %d in flight after completion", got)
	}
}

func TestPermitHeldForWholeStream(t *testing.T) {
	// A stream that pauses mid-way must keep its permit: releasing early
	// would let a third caller into a 2-slot gateway.
	inner := &slowProvider{gate: make(chan struct{})}
	p := New(inner, 1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range p.Stream(context.Background(), llm.CompletionRequest{}) {
		}
	}()
	// give the goroutine time to enter the provider and block on the gate
	time.Sleep(50 * time.Millisecond)
	if got := p.InFlight(); got != 1 {
		t.Fatalf("expected 1 permit held during paused stream, got %d", got)
	}
	close(inner.gate)
	<-done
	if got := p.InFlight(); got != 0 {
		t.Fatalf("permit not released after stream end: %d", got)
	}
}

func TestAcquireRespectsContext(t *testing.T) {
	inner := &slowProvider{gate: make(chan struct{})}
	p := New(inner, 1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range p.Stream(context.Background(), llm.CompletionRequest{}) {
		}
	}()
	time.Sleep(30 * time.Millisecond) // first caller holds the only permit

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var gotErr error
	for _, err := range p.Stream(ctx, llm.CompletionRequest{}) {
		if err != nil {
			gotErr = err
		}
	}
	if gotErr == nil {
		t.Fatal("expected context deadline error while waiting for a permit")
	}
	close(inner.gate)
	<-done
}

func TestCompleteIsCapped(t *testing.T) {
	const cap = 3
	inner := &slowProvider{delay: 20 * time.Millisecond}
	p := New(inner, cap)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := inner.peak.Load(); got > cap {
		t.Fatalf("Complete saw %d concurrent calls, cap %d", got, cap)
	}
}

func TestZeroCapIsPassThrough(t *testing.T) {
	inner := &slowProvider{delay: 5 * time.Millisecond}
	p := New(inner, 0)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range p.Stream(context.Background(), llm.CompletionRequest{}) {
			}
		}()
	}
	wg.Wait()
	if got := inner.peak.Load(); got < 2 {
		t.Fatalf("unlimited mode should run concurrently, peak=%d", got)
	}
	if p.InFlight() != 0 {
		t.Fatal("pass-through should not track permits")
	}
}

func TestStreamStopsEarlyReleasesPermit(t *testing.T) {
	inner := &slowProvider{}
	p := New(inner, 1)

	// consume only the first event, then break
	for range p.Stream(context.Background(), llm.CompletionRequest{}) {
		break
	}
	if got := p.InFlight(); got != 0 {
		t.Fatalf("early break leaked permit: %d", got)
	}
	// the cap must be reusable afterwards
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range p.Stream(context.Background(), llm.CompletionRequest{}) {
		}
	}()
	<-done
}

var _ llm.Provider = (*slowProvider)(nil)
