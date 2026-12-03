package llmcap

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

func TestSharedLimiterAcrossProviders(t *testing.T) {
	t.Setenv("ARTEX_LLM_MAX_INFLIGHT", "2")
	ResetSharedForTest()
	t.Cleanup(ResetSharedForTest)

	// Two distinct physical providers (e.g. two profiles on the same Spark
	// gateway) must share one slot budget.
	a := &slowProvider{delay: 25 * time.Millisecond}
	b := &slowProvider{delay: 25 * time.Millisecond}
	pa := WrapShared(a)
	pb := WrapShared(b)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range pa.Stream(context.Background(), llm.CompletionRequest{}) {
			}
		}()
		go func() {
			defer wg.Done()
			for range pb.Stream(context.Background(), llm.CompletionRequest{}) {
			}
		}()
	}
	wg.Wait()

	lim := SharedLimiter()
	if lim.Capacity() != 2 {
		t.Fatalf("capacity = %d, want 2", lim.Capacity())
	}
	if got := lim.Peak(); got > 2 {
		t.Fatalf("shared peak %d exceeded gateway slots", got)
	}
	if got := lim.Peak(); got < 2 {
		t.Fatalf("expected both slots used, peak=%d", got)
	}
	if lim.InFlight() != 0 {
		t.Fatalf("permits leaked: %d", lim.InFlight())
	}
}

func TestSharedUnlimitedByDefault(t *testing.T) {
	t.Setenv("ARTEX_LLM_MAX_INFLIGHT", "")
	ResetSharedForTest()
	t.Cleanup(ResetSharedForTest)

	inner := &slowProvider{delay: 5 * time.Millisecond}
	p := WrapShared(inner)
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
		t.Fatalf("unset limit should be pass-through, peak=%d", got)
	}
	if SharedLimiter().Capacity() != 0 {
		t.Fatal("unset limit should mean capacity 0 (unlimited)")
	}
}

func TestConfiguredLimitRejectsGarbage(t *testing.T) {
	t.Setenv("ARTEX_LLM_MAX_INFLIGHT", "not-a-number")
	ResetSharedForTest()
	t.Cleanup(ResetSharedForTest)
	if got := configuredLimit(); got != 0 {
		t.Fatalf("garbage config should mean unlimited, got %d", got)
	}
}
