package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
)

func TestFileSinkRoundTripAndVerify(t *testing.T) {
	dir := t.TempDir()
	s := NewFileSink(dir)
	ctx := context.Background()

	body := []byte("diff --git a/x b/x\n+fixed\n")
	a, err := s.Put(ctx, "git-diff", "worker-1", "git-repo//repo", bytes.NewReader(body), map[string]string{"intent": "42"})
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 == "" || a.Size != int64(len(body)) {
		t.Fatalf("bad artifact metadata: %+v", a)
	}
	if err := s.Verify(ctx, a.ID); err != nil {
		t.Fatalf("verify: %v", err)
	}
	rc, got, err := s.Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	if !bytes.Equal(b, body) {
		t.Fatalf("body mismatch: %q", b)
	}
	if got.Metadata["intent"] != "42" {
		t.Fatalf("metadata lost: %+v", got.Metadata)
	}
}

func TestFileSinkDetectsTampering(t *testing.T) {
	dir := t.TempDir()
	s := NewFileSink(dir)
	ctx := context.Background()

	a, err := s.Put(ctx, "log", "t", "r", bytes.NewReader([]byte("original")), nil)
	if err != nil {
		t.Fatal(err)
	}
	// corrupt the stored body
	if err := writeFile(a.URI, []byte("tampered")); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify(ctx, a.ID); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity, got %v", err)
	}
	if _, _, err := s.Get(ctx, a.ID); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Get should refuse tampered body, got %v", err)
	}
}

func TestFileSinkDeduplicatesBodies(t *testing.T) {
	dir := t.TempDir()
	s := NewFileSink(dir)
	ctx := context.Background()
	body := []byte("same content")

	a1, _ := s.Put(ctx, "k", "p", "r", bytes.NewReader(body), nil)
	a2, _ := s.Put(ctx, "k", "p", "r", bytes.NewReader(body), nil)
	if a1.SHA256 != a2.SHA256 || a1.URI != a2.URI {
		t.Fatalf("identical bodies should share storage: %s vs %s", a1.URI, a2.URI)
	}
	if a1.ID != a2.ID {
		t.Fatalf("identical bodies should share id: %s vs %s", a1.ID, a2.ID)
	}
}

func writeFile(path string, b []byte) error {
	return osWriteFile(path, b)
}

// indirection keeps the test's intent obvious
var osWriteFile = func(path string, b []byte) error {
	return os.WriteFile(path, b, 0o600)
}
