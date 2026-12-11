package extract

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"

	"downgoat/internal/disk"
)

func createTestZip(t *testing.T, zipPath string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractZipSingleFile(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "movie.mp4.zip")
	payload := []byte("hello video payload")
	createTestZip(t, zipPath, map[string][]byte{
		"movie.mp4": payload,
	})

	if !IsZipFile(zipPath) {
		t.Fatal("expected IsZipFile to return true")
	}

	dest := filepath.Join(dir, "out")
	var lastDone uint64
	res, err := ExtractZip(context.Background(), zipPath, dest, 1024, func(done, total uint64, file string) {
		lastDone = done
	})
	if err != nil {
		t.Fatalf("ExtractZip failed: %v", err)
	}
	if len(res.ExtractedFiles) != 1 {
		t.Fatalf("expected 1 extracted file, got %d", len(res.ExtractedFiles))
	}
	if filepath.Base(res.ExtractedFiles[0]) != "movie.mp4" {
		t.Fatalf("unexpected extracted path: %s", res.ExtractedFiles[0])
	}
	if lastDone != uint64(len(payload)) {
		t.Fatalf("progress done=%d, want %d", lastDone, len(payload))
	}
	got, err := os.ReadFile(res.ExtractedFiles[0])
	if err != nil || string(got) != string(payload) {
		t.Fatalf("content mismatch: got %q err=%v", string(got), err)
	}
}

func TestExtractZipInsufficientSpace(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "sample.zip")
	createTestZip(t, zipPath, map[string][]byte{
		"a.bin": []byte("1234567890"),
	})

	usage, err := disk.GetUsage(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Demand a safety buffer larger than available disk space.
	_, err = ExtractZip(context.Background(), zipPath, filepath.Join(dir, "out"), usage.AvailBytes+1024*1024, nil)
	if err == nil {
		t.Fatal("expected insufficient disk space error")
	}
}

func TestExtractZipRejectsZipSlip(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "evil.zip")
	createTestZip(t, zipPath, map[string][]byte{
		"../../escape.txt": []byte("evil"),
	})

	if _, err := InspectZip(zipPath); err == nil {
		t.Fatal("expected zip slip rejection")
	}
}
