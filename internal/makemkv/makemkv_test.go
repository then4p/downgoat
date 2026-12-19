package makemkv

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRobotFields(t *testing.T) {
	fields := ParseRobotFields(`0,2,0,"The Matrix, Reloaded \"Special\""`)
	if len(fields) != 4 {
		t.Fatalf("expected 4 fields, got %d: %#v", len(fields), fields)
	}
	if fields[0] != "0" || fields[1] != "2" || fields[2] != "0" {
		t.Fatalf("unexpected prefix fields: %#v", fields[:3])
	}
	want := `The Matrix, Reloaded "Special"`
	if fields[3] != want {
		t.Fatalf("got %q, want %q", fields[3], want)
	}
}

func TestParseDurationSec(t *testing.T) {
	cases := map[string]int{
		"2:16:18": 2*3600 + 16*60 + 18,
		"0:01:30": 90,
		"45:10":   45*60 + 10,
		"":        0,
	}
	for in, want := range cases {
		if got := ParseDurationSec(in); got != want {
			t.Errorf("ParseDurationSec(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestSelectMainTitle_PrefersFPLMainFeature(t *testing.T) {
	titles := []TitleInfo{
		{ID: 0, Duration: "2:10:00", DurationSec: 7800, Chapters: 20, SizeBytes: 30_000_000_000},
		{ID: 1, Duration: "2:08:00", DurationSec: 7680, Chapters: 24, SizeBytes: 29_000_000_000, Comment: "FPL_MainFeature"},
		{ID: 2, Duration: "0:15:00", DurationSec: 900, Chapters: 2, SizeBytes: 2_000_000_000},
	}
	chosen, reason, err := SelectMainTitle(titles, 1200)
	if err != nil {
		t.Fatalf("SelectMainTitle error: %v", err)
	}
	if chosen.ID != 1 {
		t.Fatalf("expected title #1 (FPL_MainFeature), got #%d (%s)", chosen.ID, reason)
	}
	if !strings.Contains(reason, "main feature") {
		t.Fatalf("unexpected reason: %q", reason)
	}
}

func TestSelectMainTitle_LongestAndChapters(t *testing.T) {
	titles := []TitleInfo{
		{ID: 0, Duration: "0:05:00", DurationSec: 300, Chapters: 1, SizeBytes: 500_000_000},
		{ID: 1, Duration: "2:16:30", DurationSec: 8190, Chapters: 1, SizeBytes: 25_000_000_000, SizeHuman: "23.3 GB"},
		{ID: 2, Duration: "2:16:10", DurationSec: 8170, Chapters: 38, SizeBytes: 28_000_000_000, SizeHuman: "26.1 GB"},
	}
	chosen, _, err := SelectMainTitle(titles, 1200)
	if err != nil {
		t.Fatalf("SelectMainTitle error: %v", err)
	}
	if chosen.ID != 2 {
		t.Fatalf("expected title #2 (richer chapters & size within tolerance), got #%d", chosen.ID)
	}
}

func TestSelectMainTitle_FallbackBelowMinLength(t *testing.T) {
	titles := []TitleInfo{
		{ID: 0, Duration: "0:12:00", DurationSec: 720, Chapters: 4, SizeBytes: 900_000_000},
		{ID: 1, Duration: "0:03:00", DurationSec: 180, Chapters: 1, SizeBytes: 200_000_000},
	}
	chosen, reason, err := SelectMainTitle(titles, 1200)
	if err != nil {
		t.Fatalf("SelectMainTitle error: %v", err)
	}
	if chosen.ID != 0 {
		t.Fatalf("expected fallback title #0, got #%d", chosen.ID)
	}
	if !strings.Contains(reason, "below 20m min") {
		t.Fatalf("expected fallback note in reason, got %q", reason)
	}
}

func TestSyncKey(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	if err := SyncKey("T-test-key-123"); err != nil {
		t.Fatalf("SyncKey failed: %v", err)
	}
	confPath := filepath.Join(tmp, ".MakeMKV", "settings.conf")
	data, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("read settings.conf: %v", err)
	}
	if !strings.Contains(string(data), `app_Key = "T-test-key-123"`) {
		t.Fatalf("unexpected settings.conf: %q", string(data))
	}

	// Preserve existing settings when rotating key.
	if err := os.WriteFile(confPath, append(data, []byte("app_DefaultSelectionString = \"+sel:all\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SyncKey("T-new-key-456"); err != nil {
		t.Fatalf("SyncKey rotate failed: %v", err)
	}
	data2, _ := os.ReadFile(confPath)
	s := string(data2)
	if strings.Contains(s, "T-test-key-123") || !strings.Contains(s, `app_Key = "T-new-key-456"`) || !strings.Contains(s, "app_DefaultSelectionString") {
		t.Fatalf("unexpected rotated settings.conf: %q", s)
	}
}

func TestSanitizeName(t *testing.T) {
	got := SanitizeName("THE_MATRIX: Reloaded / (1999)?  ")
	if got != "THE MATRIX Reloaded 1999" {
		t.Fatalf("SanitizeName = %q", got)
	}
}

func TestScanAndRipWithFakeMakeMKV(t *testing.T) {
	tmp := t.TempDir()
	fakeBin := filepath.Join(tmp, "makemkvcon")
	script := `#!/bin/sh
cmd=""
for arg in "$@"; do
  case "$arg" in
    info|mkv) cmd="$arg" ;;
  esac
done
if [ "$cmd" = "info" ]; then
  echo 'MSG:1005,0,1,"MakeMKV v1.17.8 linux(x64-release) started","%1 started","MakeMKV v1.17.8"'
  echo 'CINFO:1,6209,"Blu-ray disc"'
  echo 'CINFO:2,0,"The Matrix"'
  echo 'CINFO:32,0,"THE_MATRIX"'
  echo 'TINFO:0,2,0,"The Matrix"'
  echo 'TINFO:0,8,0,"38"'
  echo 'TINFO:0,9,0,"2:16:18"'
  echo 'TINFO:0,10,0,"28.4 GB"'
  echo 'TINFO:0,11,0,"30512345678"'
  echo 'TINFO:0,16,0,"00800.mpls"'
  echo 'TINFO:0,27,0,"title_t00.mkv"'
  echo 'SINFO:0,0,1,6201,"Video"'
  echo 'SINFO:0,0,6,0,"Mpeg4"'
  echo 'SINFO:0,0,19,0,"1920x1080"'
  echo 'SINFO:0,1,1,6202,"Audio"'
  echo 'SINFO:0,1,3,0,"eng"'
  echo 'SINFO:0,1,6,0,"DTS-HD MA"'
  echo 'SINFO:0,2,1,6203,"Subtitles"'
  echo 'SINFO:0,2,3,0,"hun"'
  echo 'TINFO:1,2,0,"Trailer"'
  echo 'TINFO:1,8,0,"1"'
  echo 'TINFO:1,9,0,"0:02:15"'
  echo 'TINFO:1,11,0,"150000000"'
  echo 'PRGV:65536,65536,65536'
  exit 0
fi
if [ "$cmd" = "mkv" ]; then
  # Last argument is destination dir
  for last; do :; done
  echo 'PRGT:5024,0,"Saving to MKV file"'
  echo 'PRGC:5003,0,"Saving title 0"'
  echo 'PRGV:32768,32768,65536'
  printf 'fake-mkv-payload-bytes' > "$last/title_t00.mkv"
  echo 'PRGV:65536,65536,65536'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ok, ver := CheckCapability(ctx, fakeBin)
	if !ok || !strings.Contains(ver, "MakeMKV") {
		t.Fatalf("CheckCapability = (%v, %q)", ok, ver)
	}

	disc, err := ScanDisc(ctx, fakeBin, "/dev/sr0", 1200, nil, nil)
	if err != nil {
		t.Fatalf("ScanDisc failed: %v", err)
	}
	if disc.DiscName != "The Matrix" || disc.VolumeName != "THE_MATRIX" || len(disc.Titles) != 2 {
		t.Fatalf("unexpected disc info: %+v", disc)
	}
	if !strings.Contains(disc.Titles[0].TrackSummary, "1920x1080 Mpeg4") ||
		!strings.Contains(disc.Titles[0].TrackSummary, "eng (DTS-HD MA)") ||
		!strings.Contains(disc.Titles[0].TrackSummary, "Subs: hun") {
		t.Fatalf("unexpected TrackSummary: %q", disc.Titles[0].TrackSummary)
	}

	chosen, _, err := SelectMainTitle(disc.Titles, 1200)
	if err != nil || chosen.ID != 0 {
		t.Fatalf("SelectMainTitle = (%+v, %v)", chosen, err)
	}

	outDir := filepath.Join(tmp, "rips")
	var lastPct float64
	res, err := RipTitle(ctx, fakeBin, "/dev/sr0", 1200, chosen, disc.DisplayName(""), outDir, true,
		func(pct float64, detail string, written, speed, eta int64) {
			lastPct = pct
		}, nil)
	if err != nil {
		t.Fatalf("RipTitle failed: %v", err)
	}
	if lastPct != 100 {
		t.Fatalf("expected final progress 100, got %.1f", lastPct)
	}
	wantPath := filepath.Join(outDir, "The Matrix", "The Matrix.mkv")
	if res.OutputPath != wantPath {
		t.Fatalf("got OutputPath %q, want %q", res.OutputPath, wantPath)
	}
	if res.SizeBytes != int64(len("fake-mkv-payload-bytes")) {
		t.Fatalf("unexpected SizeBytes: %d", res.SizeBytes)
	}
}
