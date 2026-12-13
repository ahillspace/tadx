package lastcommand

import (
	"context"
	"encoding/json"
	"github.com/ahillspace/tadx/internal/value"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreReplacesOneResultAndMarksOversize(t *testing.T) {
	s := Store{filepath.Join(t.TempDir(), "last.json")}
	ctx := context.Background()
	for _, id := range []string{"first", "second"} {
		if err := s.Save(ctx, value.SavedExecution{Operation: id, RecordedAt: time.Now(), Result: json.RawMessage(`{"ok":true}`)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Read(ctx)
	if err != nil || got.Operation != "second" {
		t.Fatal(got, err)
	}
	data, _ := json.Marshal(strings.Repeat("x", MaxBytes))
	if err := s.Save(ctx, value.SavedExecution{Operation: "large", RecordedAt: time.Now(), Result: data}); err != nil {
		t.Fatal(err)
	}
	got, err = s.Read(ctx)
	if err != nil || got.Operation != "large" || got.Unavailable == "" || len(got.Result) != 0 {
		t.Fatal(got, err)
	}
	if err := s.Save(ctx, value.SavedExecution{Operation: "next", RecordedAt: time.Now(), Result: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("replacing an unavailable result: %v", err)
	}
}

func TestSavePreservesUnrecognizedFiles(t *testing.T) {
	for _, original := range []string{"unfinished work", `{"notes":"keep"}`, `{"recorded_at":"2025-04-10T00:00:00Z","operation":"import"}`} {
		s := Store{filepath.Join(t.TempDir(), "last-result.json")}
		if err := os.WriteFile(s.Path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(t.Context(), value.SavedExecution{Operation: "version", RecordedAt: time.Now(), Result: json.RawMessage(`{}`)}); err == nil {
			t.Errorf("save succeeded over %q", original)
		}
		if got, err := os.ReadFile(s.Path); err != nil || string(got) != original {
			t.Errorf("want %q, got %q, %v", original, got, err)
		}
	}
}
