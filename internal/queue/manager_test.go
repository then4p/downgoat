package queue

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/drive"
	"downgoat/internal/jellyfin"
	"downgoat/internal/makemkv"
)

func TestQueueDownloadRateLimitAndZipExtract(t *testing.T) {
	// Build a ~200 KiB zip payload in memory.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("readme.txt")
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("downgoat-test-line\n"), 12000) // ~228 KB uncompressed
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		http.ServeContent(w, r, "bundle.zip", time.Now(), bytes.NewReader(zipBytes))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.DownloadDir = filepath.Join(dir, "downloads")
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.AutoExtract = true
	cfg.DeleteArchiveOnExtract = true
	cfg.AutoReencode = false
	cfg.MinFreeSpaceMB = 1
	cfg.RateLimitBytesPerSec = 500 * 1024 // 500 KiB/s

	store, err := config.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	added, err := mgr.AddURLs(AddRequest{URLs: []string{srv.URL + "/bundle.zip"}})
	if err != nil {
		t.Fatalf("AddURLs failed: %v", err)
	}
	jobID := added[0].ID

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		job, ok := mgr.GetJob(jobID)
		if !ok {
			t.Fatal("job disappeared")
		}
		if job.State == StateCompleted {
			if len(job.ExtractedFiles) != 1 {
				t.Fatalf("expected 1 extracted file, got %v", job.ExtractedFiles)
			}
			got, err := os.ReadFile(job.ExtractedFiles[0])
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("extracted file mismatch: err=%v len=%d", err, len(got))
			}
			// Archive should have been deleted.
			if _, err := os.Stat(filepath.Join(cfg.DownloadDir, "bundle.zip")); !os.IsNotExist(err) {
				t.Fatalf("expected source zip to be deleted after extraction")
			}
			return
		}
		if job.State == StateFailed {
			t.Fatalf("job failed unexpectedly: %s (logs=%v)", job.Error, job.Logs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for job completion")
}

func TestPerJobToggleSkipsExtract(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("inside.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("hello"))
	_ = zw.Close()
	zipBytes := zipBuf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "keepme.zip", time.Now(), bytes.NewReader(zipBytes))
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfg := config.Default()
	cfg.DownloadDir = filepath.Join(dir, "downloads")
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.AutoExtract = true // global default is ON
	cfg.AutoReencode = true
	cfg.MinFreeSpaceMB = 1

	store, err := config.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	no := false
	added, err := mgr.AddURLs(AddRequest{
		URLs:         []string{srv.URL + "/keepme.zip"},
		AutoExtract:  &no,
		AutoReencode: &no,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := added[0].ID

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, _ := mgr.GetJob(jobID)
		if job.State == StateCompleted {
			if len(job.ExtractedFiles) != 0 {
				t.Fatalf("expected no extraction when per-job auto_extract=false, got %v", job.ExtractedFiles)
			}
			if _, err := os.Stat(filepath.Join(cfg.DownloadDir, "keepme.zip")); err != nil {
				t.Fatalf("expected keepme.zip to remain intact: %v", err)
			}
			return
		}
		if job.State == StateFailed {
			t.Fatalf("unexpected failure: %s", job.Error)
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("timed out waiting for job completion")
}

func TestQueueOrderAndReorder(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DownloadDir = filepath.Join(dir, "downloads")
	cfg.StateDir = filepath.Join(dir, "state")

	store, err := config.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	mgr.SetQueuePaused(true)
	j1, err := mgr.AddURLs(AddRequest{URLs: []string{"http://example.com/first.mkv"}})
	if err != nil {
		t.Fatal(err)
	}
	j2, err := mgr.AddURLs(AddRequest{URLs: []string{"http://example.com/second.mkv"}})
	if err != nil {
		t.Fatal(err)
	}
	j3, err := mgr.AddURLs(AddRequest{URLs: []string{"http://example.com/third.mkv"}})
	if err != nil {
		t.Fatal(err)
	}

	// Second/third downloads should appear below earlier downloads.
	snap := mgr.Snapshot()
	if len(snap.Jobs) != 3 || snap.Jobs[0].ID != j1[0].ID || snap.Jobs[1].ID != j2[0].ID || snap.Jobs[2].ID != j3[0].ID {
		t.Fatalf("expected FIFO order [1,2,3], got [%s,%s,%s]", snap.Jobs[0].Filename, snap.Jobs[1].Filename, snap.Jobs[2].Filename)
	}

	// Reorder to [3, 1, 2].
	if err := mgr.ReorderJobs([]string{j3[0].ID, j1[0].ID, j2[0].ID}); err != nil {
		t.Fatal(err)
	}
	snap = mgr.Snapshot()
	if snap.Jobs[0].ID != j3[0].ID || snap.Jobs[1].ID != j1[0].ID || snap.Jobs[2].ID != j2[0].ID {
		t.Fatalf("expected reordered [3,1,2], got [%s,%s,%s]", snap.Jobs[0].Filename, snap.Jobs[1].Filename, snap.Jobs[2].Filename)
	}
}

type fakeJellyfinRunner struct {
	match jellyfin.Match
}

func (f fakeJellyfinRunner) ProbeDrive(context.Context, string) drive.Status {
	return drive.Status{State: drive.StateDisconnected}
}
func (f fakeJellyfinRunner) EjectDrive(context.Context, string, string) error { return nil }
func (f fakeJellyfinRunner) CheckDiscCapabilities(context.Context, config.Config) (bool, string, bool) {
	return false, "", false
}
func (f fakeJellyfinRunner) ScanDisc(context.Context, string, string, int, func(float64, string), func(string)) (*makemkv.DiscInfo, error) {
	return nil, nil
}
func (f fakeJellyfinRunner) RipTitle(context.Context, string, string, int, makemkv.TitleInfo, string, string, bool, makemkv.ProgressCallback, func(string)) (*makemkv.RipResult, error) {
	return nil, nil
}
func (f fakeJellyfinRunner) IdentifyTitle(context.Context, string, string, int) (jellyfin.Result, error) {
	m := f.match
	return jellyfin.Result{Match: &m, MediaType: m.MediaType, Title: m.Title, Year: m.Year}, nil
}

func TestDownloadAutoCopyToJellyfinAndDelete(t *testing.T) {
	videoBytes := bytes.Repeat([]byte("fake-mkv-data"), 2048)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "The.Matrix.1999.mkv", time.Now(), bytes.NewReader(videoBytes))
	}))
	defer srv.Close()

	dir := t.TempDir()
	moviesDir := filepath.Join(dir, "jellyfin_movies")
	if err := os.MkdirAll(moviesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.DownloadDir = filepath.Join(dir, "downloads")
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.AutoReencode = false
	cfg.MinFreeSpaceMB = 1
	cfg.JellyfinMoviesDir = moviesDir
	cfg.JellyfinAutoCopy = true

	store, err := config.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManagerWithDiscRunner(store, fakeJellyfinRunner{
		match: jellyfin.Match{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999, MediaType: jellyfin.MediaMovie},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	added, err := mgr.AddURLs(AddRequest{URLs: []string{srv.URL + "/The.Matrix.1999.mkv"}})
	if err != nil {
		t.Fatal(err)
	}
	jobID := added[0].ID

	var destPath string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, ok := mgr.GetJob(jobID)
		if !ok {
			t.Fatal("job disappeared")
		}
		if j.State == StateFailed {
			t.Fatalf("download failed: %s", j.Error)
		}
		if j.State == StateCompleted && j.Jellyfin != nil && j.Jellyfin.Status == JellyfinDone {
			destPath = j.Jellyfin.DestPath
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if destPath == "" {
		j, _ := mgr.GetJob(jobID)
		t.Fatalf("timed out waiting for Jellyfin copy; state=%s jellyfin=%+v", j.State, j.Jellyfin)
	}

	got, err := os.ReadFile(destPath)
	if err != nil || !bytes.Equal(got, videoBytes) {
		t.Fatalf("jellyfin copy mismatch: err=%v len=%d", err, len(got))
	}

	// Delete local downloaded file; Jellyfin copy must remain.
	if _, err := mgr.DeleteRip(jobID); err != nil {
		t.Fatalf("DeleteRip on download failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DownloadDir, "The.Matrix.1999.mkv")); !os.IsNotExist(err) {
		t.Fatalf("expected downloaded file to be removed, got err=%v", err)
	}
	if _, err := os.Stat(destPath); err != nil {
		t.Fatalf("expected Jellyfin copy to remain: %v", err)
	}
}
