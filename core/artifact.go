// Package core — artifact model and content-addressed sink.
package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Artifact is the uniform evidence envelope. Every plugin emits these; the
// verifier and the reporter consume only these, never plugin-specific types.
type Artifact struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	URI      string            `json:"uri"`
	SHA256   string            `json:"sha256"`
	Size     int64             `json:"size"`
	Producer string            `json:"producer,omitempty"`
	Resource string            `json:"resource,omitempty"`
	Created  time.Time         `json:"created"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// ArtifactSink persists and verifies evidence.
type ArtifactSink interface {
	Put(ctx context.Context, kind, producer, resource string, r io.Reader, metadata map[string]string) (Artifact, error)
	Get(ctx context.Context, id string) (io.ReadCloser, Artifact, error)
	Verify(ctx context.Context, id string) error
}

// FileSink stores bodies under <Dir>/blobs/<first2>/<sha256>.bin. Writes are
// staged, fsynced, hashed and atomically renamed; reads re-verify length and
// hash. This is the same discipline as ARTEX's evidence.Store, decoupled from
// the HTTP traffic domain.
type FileSink struct {
	Dir string
}

func NewFileSink(dir string) *FileSink { return &FileSink{Dir: dir} }

func (s *FileSink) blobPath(hash string) (string, error) {
	if len(hash) != 64 {
		return "", fmt.Errorf("invalid artifact hash")
	}
	if _, err := hex.DecodeString(hash); err != nil || strings.ToLower(hash) != hash {
		return "", fmt.Errorf("invalid artifact hash")
	}
	return filepath.Join(s.Dir, "blobs", hash[:2], hash+".bin"), nil
}

func (s *FileSink) metaPath(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, `/\\`) {
		return "", fmt.Errorf("invalid artifact id %q", id)
	}
	return filepath.Join(s.Dir, "meta", id+".json"), nil
}

func (s *FileSink) Put(_ context.Context, kind, producer, resource string, r io.Reader, metadata map[string]string) (Artifact, error) {
	stage := filepath.Join(s.Dir, ".staging")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return Artifact{}, err
	}
	f, err := os.CreateTemp(stage, "body-")
	if err != nil {
		return Artifact{}, err
	}
	defer func() { f.Close(); os.Remove(f.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		return Artifact{}, err
	}
	if err := f.Sync(); err != nil {
		return Artifact{}, err
	}
	hash := hex.EncodeToString(h.Sum(nil))
	final, err := s.blobPath(hash)
	if err != nil {
		return Artifact{}, err
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return Artifact{}, err
	}
	if err := os.Rename(f.Name(), final); err != nil {
		return Artifact{}, err
	}
	a := Artifact{
		ID:       "art_" + hash[:16],
		Kind:     kind,
		URI:      final,
		SHA256:   hash,
		Size:     n,
		Producer: producer,
		Resource: resource,
		Created:  time.Now().UTC(),
		Metadata: metadata,
	}
	if err := s.writeMeta(a); err != nil {
		return Artifact{}, err
	}
	return a, nil
}

func (s *FileSink) writeMeta(a Artifact) error {
	dir := filepath.Join(s.Dir, "meta")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p, err := s.metaPath(a.ID)
	if err != nil {
		return err
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func (s *FileSink) readMeta(id string) (Artifact, error) {
	p, err := s.metaPath(id)
	if err != nil {
		return Artifact{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return Artifact{}, err
	}
	var a Artifact
	if err := json.Unmarshal(b, &a); err != nil {
		return Artifact{}, err
	}
	return a, nil
}

func (s *FileSink) Get(_ context.Context, id string) (io.ReadCloser, Artifact, error) {
	a, err := s.readMeta(id)
	if err != nil {
		return nil, Artifact{}, err
	}
	if err := verifyFile(a.URI, a.SHA256, a.Size); err != nil {
		return nil, Artifact{}, err
	}
	f, err := os.Open(a.URI)
	if err != nil {
		return nil, Artifact{}, err
	}
	return f, a, nil
}

func (s *FileSink) Verify(_ context.Context, id string) error {
	a, err := s.readMeta(id)
	if err != nil {
		return err
	}
	return verifyFile(a.URI, a.SHA256, a.Size)
}

func verifyFile(path, hash string, length int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if n != length || hex.EncodeToString(h.Sum(nil)) != hash {
		return ErrIntegrity
	}
	return nil
}
