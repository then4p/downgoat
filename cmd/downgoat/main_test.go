package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectVideoTargetsRecursiveToggle(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "season1")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(dir, "top.mkv"),
		filepath.Join(dir, "top.downgoat.part.mkv"),
		filepath.Join(dir, "notes.txt"),
		filepath.Join(sub, "ep01.mp4"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Non-recursive should only pick top.mkv.
	got, err := collectVideoTargets(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || filepath.Base(got[0]) != "top.mkv" {
		t.Fatalf("non-recursive got %v, want [top.mkv]", got)
	}

	// Recursive should pick both top.mkv and season1/ep01.mp4 (still skipping .downgoat.part.mkv).
	gotRec, err := collectVideoTargets(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotRec) != 2 {
		t.Fatalf("recursive got %v, want 2 files", gotRec)
	}
}
