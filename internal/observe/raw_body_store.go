package observe

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// RawBodyStore is the deferred-upload backend the BufferedEmitter's drain
// worker pool calls to persist >256KB raw-body payloads to external storage.
// Implementations (FileRawBodyStore / S3RawBodyStore) MUST be safe for
// concurrent use; the drain pool spawns multiple workers.
type RawBodyStore interface {
	PutRawBody(ctx context.Context, event *model.RawBodyEvent, payload []byte) (string, error)
}

type FileRawBodyStore struct {
	root string
}

func NewFileRawBodyStore(root string) *FileRawBodyStore {
	if root == "" {
		return nil
	}
	return &FileRawBodyStore{root: root}
}

func (s *FileRawBodyStore) PutRawBody(_ context.Context, event *model.RawBodyEvent, payload []byte) (string, error) {
	if s == nil || s.root == "" {
		return "", fmt.Errorf("file store not configured")
	}
	if event == nil {
		return "", fmt.Errorf("raw body event is nil")
	}
	capturedAt := time.UnixMicro(event.CapturedAt).UTC()
	dayDir := filepath.Join(s.root, capturedAt.Format("2006"), capturedAt.Format("01"), capturedAt.Format("02"), safePathSegment(event.RequestID))
	if err := os.MkdirAll(dayDir, 0o700); err != nil {
		return "", err
	}
	shaPrefix := "empty"
	if decoded, err := hex.DecodeString(event.PayloadSHA256); err == nil && len(decoded) > 0 {
		shaPrefix = event.PayloadSHA256[:min(len(event.PayloadSHA256), 8)]
	}
	name := fmt.Sprintf("%s-%d-%s.raw", safePathSegment(string(event.CaptureKind)), event.AttemptIndex, shaPrefix)
	path := filepath.Join(dayDir, name)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return (&url.URL{Scheme: "file", Path: abs}).String(), nil
}

func safePathSegment(s string) string {
	if s == "" {
		return "unknown"
	}
	out := []byte(s)
	for i, b := range out {
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' {
			continue
		}
		out[i] = '_'
	}
	return string(out)
}
