package backend

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureMasterKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLACAPI_MASTER_KEY", "")

	key1, err := EnsureMasterKey(dir)
	if err != nil {
		t.Fatalf("EnsureMasterKey failed: %v", err)
	}
	if key1 == "" {
		t.Fatal("EnsureMasterKey returned empty key")
	}

	if _, statErr := os.Stat(filepath.Join(dir, ".master_key")); statErr != nil {
		t.Fatalf("expected .master_key file: %v", statErr)
	}

	key2, err := EnsureMasterKey(dir)
	if err != nil {
		t.Fatalf("second EnsureMasterKey failed: %v", err)
	}
	if key1 != key2 {
		t.Errorf("expected persisted key %q, got %q", key1, key2)
	}
}

func TestProgressDeltaBuffer(t *testing.T) {
	applyProgressDelta(ProgressDelta{
		Seq:   10,
		Reset: true,
		Items: map[string]ProgressItem{
			"a": {ItemID: "a", Progress: 0.5, Status: "downloading", IsDownloading: true},
		},
	})
	applyProgressDelta(ProgressDelta{
		Seq:     11,
		Removed: []string{"a"},
		Items: map[string]ProgressItem{
			"b": {ItemID: "b", Progress: 0.25, Status: "downloading", IsDownloading: true},
		},
	})

	d := GetDownloadProgressDelta(10)
	if d.Seq != 11 {
		t.Fatalf("expected seq 11, got %d", d.Seq)
	}
	if _, ok := d.Items["b"]; !ok {
		t.Fatalf("expected item b in delta since 10")
	}
	if len(d.Removed) != 1 || d.Removed[0] != "a" {
		t.Fatalf("expected removed [a], got %v", d.Removed)
	}

	// Verify Reset clears prior items cleanly.
	applyProgressDelta(ProgressDelta{
		Seq:   1,
		Reset: true,
		Items: map[string]ProgressItem{
			"c": {ItemID: "c", Progress: 0.1, Status: "preparing"},
		},
	})
	dReset := GetDownloadProgressDelta(0)
	if _, stale := dReset.Items["b"]; stale {
		t.Fatalf("expected item b to be cleared on Reset, got %+v", dReset.Items)
	}
	if _, ok := dReset.Items["c"]; !ok {
		t.Fatalf("expected item c after Reset")
	}
}
