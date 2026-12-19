package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
	"downgoat/internal/extract"
	"downgoat/internal/media"
	"downgoat/internal/queue"
	"downgoat/internal/web"
)

func main() {
	cfg := config.Default()
	cfg.ApplyEnv()

	var (
		extractMode   bool
		deleteArchive bool
		reencodeMode  bool
		recursive     bool
		targetFile    string
		encodeAlias   string
		encodeSuffix  string
		keepOriginal  bool
		copyAudio     bool
		reencodeAud   bool
		jsonOut       bool
		progressMode  int
	)

	flag.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	flag.StringVar(&cfg.DownloadDir, "downloads", cfg.DownloadDir, "Download directory")
	flag.StringVar(&cfg.RipDir, "rips", cfg.RipDir, "Optional separate directory for disc rips (defaults to --downloads)")
	flag.StringVar(&cfg.StateDir, "state", cfg.StateDir, "State/config directory")
	flag.Int64Var(&cfg.RateLimitBytesPerSec, "rate-limit", cfg.RateLimitBytesPerSec, "Global download rate limit in bytes/sec (0 = unlimited)")
	flag.Float64Var(&cfg.VMAFTarget, "vmaf-target", cfg.VMAFTarget, "Target minimum VMAF score for visual transparency")
	flag.Float64Var(&cfg.MinSavingsPercent, "min-savings", cfg.MinSavingsPercent, "Minimum % file size savings required to replace original")
	flag.StringVar(&cfg.QSVPreset, "preset", cfg.QSVPreset, "Intel QSV preset (fast, medium, slow, slower, veryslow)")
	flag.StringVar(&cfg.FFmpegBin, "ffmpeg", cfg.FFmpegBin, "Path to ffmpeg binary")
	flag.StringVar(&cfg.FFprobeBin, "ffprobe", cfg.FFprobeBin, "Path to ffprobe binary")

	flag.StringVar(&cfg.Device, "device", cfg.Device, "Optical drive device path or 'auto' (prefers USB drives)")
	flag.IntVar(&cfg.PollIntervalSec, "poll", cfg.PollIntervalSec, "Optical drive polling interval in seconds")
	flag.IntVar(&cfg.MinTitleLengthSec, "min-title-sec", cfg.MinTitleLengthSec, "Minimum title length in seconds for main movie selection")
	flag.BoolVar(&cfg.AutoRip, "auto-rip", cfg.AutoRip, "Automatically rip main movie when a disc is inserted")
	flag.BoolVar(&cfg.PickTitle, "pick-title", cfg.PickTitle, "Pause after MakeMKV scan to pick which title to rip")
	flag.BoolVar(&cfg.AutoEject, "auto-eject", cfg.AutoEject, "Automatically eject disc after ripping completes")
	flag.StringVar(&cfg.MakeMKVBin, "makemkv", cfg.MakeMKVBin, "Path to makemkvcon binary")
	flag.StringVar(&cfg.EjectBin, "eject", cfg.EjectBin, "Path to eject binary")

	flag.BoolVar(&extractMode, "extract", false, "Extract ZIP archive(s) with disk space check")
	flag.BoolVar(&deleteArchive, "delete-archive", false, "Delete source ZIP after verified extraction (CLI mode)")
	flag.BoolVar(&reencodeMode, "reencode", false, "Run video re-encoding (probe, QSV/VMAF search, encode, verify, replace)")
	flag.BoolVar(&recursive, "r", false, "Recurse into subdirectories when target is a directory")
	flag.BoolVar(&recursive, "recursive", false, "Recurse into subdirectories when target is a directory")
	flag.StringVar(&targetFile, "file", "", "Target file or directory (alias: --path, --dir, or positional arg)")
	flag.StringVar(&targetFile, "f", "", "Shorthand for --file")
	flag.StringVar(&targetFile, "path", "", "Target file or directory")
	flag.StringVar(&targetFile, "p", "", "Shorthand for --path")
	flag.StringVar(&targetFile, "dir", "", "Target directory")
	flag.StringVar(&targetFile, "d", "", "Shorthand for --dir")
	flag.StringVar(&encodeAlias, "encode", "", "Alias for --reencode --path <path>")
	flag.StringVar(&encodeSuffix, "suffix", "", "Optional output filename suffix (e.g. _encoded); keeps original when set")
	flag.BoolVar(&keepOriginal, "keep-original", false, "Keep original file instead of replacing in-place")
	flag.BoolVar(&copyAudio, "copy-audio", false, "Copy all audio streams verbatim (default unless --reencode-audio is set)")
	flag.BoolVar(&reencodeAud, "reencode-audio", cfg.ReencodeAudio, "Re-encode qualifying audio streams to Opus instead of copying")
	flag.IntVar(&progressMode, "progress", 1, "CLI progress style: 1 = scrolling logs, 2 = single-line in-place bar with step indicator & ETA")
	flag.BoolVar(&jsonOut, "json", false, "Print full JSON report(s) after CLI run")

	flag.Usage = func() {
		w := flag.CommandLine.Output()
		fmt.Fprint(w, `downgoat — download manager & Intel QSV low-power + VMAF video processor

Usage:
  downgoat [server flags]
  downgoat [--extract] [--reencode] [-r] [cli flags] <file-or-dir>

Examples:
  downgoat --reencode ./movie.mkv --progress 2
  downgoat --reencode -r ./tv_shows/ --progress 2
  downgoat --extract --reencode ./archive.zip --suffix _encoded

Standalone CLI Flags:
  <file-or-dir>          Positional target file or directory (or use --path/-p, --file/-f, --dir/-d)
  -r, --recursive        Recurse into subdirectories when target is a directory (default: top-level only)
  --extract              Extract ZIP archive(s) after verifying free disk space
  --delete-archive       Delete source ZIP after verified extraction (default: false)
  --reencode             Probe, QSV/VMAF search, encode, verify, and replace video(s)
  --encode <path>        Alias for --reencode <path>
  --copy-audio           Copy all audio streams verbatim (default: true)
  --reencode-audio       Re-encode qualifying audio streams to Opus instead of copying
  --keep-original        Keep original file instead of replacing in-place
  --suffix <str>         Output filename suffix (e.g. _encoded); implies --keep-original
  --progress <1|2>       1 = scrolling logs (default), 2 = single-line bar with (1/3) step & ETA
  --json                 Print full JSON report(s) after CLI run

Encoding & Quality Flags:
  --preset <name>        Intel QSV preset: fast, medium, slow, slower, veryslow (default: medium)
  --vmaf-target <float>  Minimum mean VMAF score for visual transparency (default: 93.0)
  --min-savings <float>  Minimum % size reduction required to replace original (default: 25.0)
  --ffmpeg <path>        Path to ffmpeg binary (default: ffmpeg)
  --ffprobe <path>       Path to ffprobe binary (default: ffprobe)

Server Flags:
  --listen <addr>        HTTP listen address (default: :8080)
  --downloads <dir>      Download directory (default: ./downloads)
  --state <dir>          State/config directory (default: ./data)
  --rate-limit <bytes>   Global download speed limit in bytes/sec, 0 = unlimited (default: 0)

Environment Variables:
  All defaults can also be set via DOWNGOAT_* variables (see CONFIGURATION.md).
`)
	}
	flag.Parse()

	if encodeAlias != "" {
		reencodeMode = true
		if targetFile == "" {
			targetFile = encodeAlias
		}
	}
	if extractMode || reencodeMode || targetFile != "" {
		if targetFile == "" && flag.NArg() > 0 {
			targetFile = flag.Arg(0)
		}
		if targetFile == "" {
			log.Fatalf("CLI mode requires a target path (positional <file-or-dir> or --path/--file/--dir)")
		}
		if !extractMode && !reencodeMode {
			log.Fatalf("specify at least one step: --extract and/or --reencode")
		}
		if copyAudio {
			cfg.ReencodeAudio = false
		} else {
			cfg.ReencodeAudio = reencodeAud
		}
		if err := cfg.Validate(); err != nil {
			log.Fatalf("invalid config: %v", err)
		}
		runStandaloneCLI(cfg, targetFile, recursive, extractMode, deleteArchive, reencodeMode, encodeSuffix, keepOriginal || encodeSuffix != "", progressMode, jsonOut)
		return
	}

	store, err := config.NewStore(cfg)
	if err != nil {
		log.Fatalf("init config store: %v", err)
	}

	mgr, err := queue.NewManager(store)
	if err != nil {
		log.Fatalf("init queue manager: %v", err)
	}
	defer mgr.Close()

	caps := mgr.Capabilities()
	log.Printf("downgoat starting on %s (downloads=%s, rips=%s, state=%s, device=%s)", cfg.ListenAddr, cfg.DownloadDir, cfg.EffectiveRipDir(), cfg.StateDir, cfg.Device)
	log.Printf("capabilities: ffmpeg=%v ffprobe=%v qsv_low_power=%v (%s) libvmaf=%v makemkv=%v (%s) eject=%v",
		caps.FFmpegAvailable, caps.FFprobeAvailable, caps.QSVLowPower, caps.QSVDetail, caps.LibVMAF,
		caps.MakeMKVAvailable, caps.MakeMKVDetail, caps.EjectAvailable)

	srvHandler, err := web.NewServer(mgr)
	if err != nil {
		log.Fatalf("init web server: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srvHandler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http listen: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("received %s, shutting down...", sig)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}

func runStandaloneCLI(cfg config.Config, targetPath string, recursive, doExtract, deleteArchive, doReencode bool, suffix string, keepOriginal bool, progressMode int, jsonOut bool) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var videoFiles []string

	// Optional Step 0: ZIP extraction (single .zip or .zip files inside a directory).
	if doExtract {
		zips, err := collectZipTargets(targetPath, recursive)
		if err != nil {
			log.Fatalf("resolve target %s: %v", targetPath, err)
		}
		if len(zips) == 0 && !doReencode {
			if st, err := os.Stat(targetPath); err == nil && st.IsDir() && !recursive {
				log.Fatalf("no ZIP files found in %s (pass -r / --recursive to include subdirectories)", targetPath)
			}
			log.Fatalf("no ZIP files found at %s", targetPath)
		}
		minBuf := uint64(cfg.MinFreeSpaceMB) * 1024 * 1024
		for i, zp := range zips {
			if ctx.Err() != nil {
				break
			}
			destDir := filepath.Dir(zp)
			var bar *inlineProgress
			if progressMode == 2 {
				bar = newInlineProgress(i+1, len(zips), filepath.Base(zp))
			} else {
				log.Printf("=== [extract %d/%d] %s ===", i+1, len(zips), zp)
			}
			start := time.Now()
			res, err := extract.ExtractZip(ctx, zp, destDir, minBuf, func(done, total uint64, curFile string) {
				pct := 0.0
				if total > 0 {
					pct = (float64(done) / float64(total)) * 100.0
				}
				if bar != nil {
					bar.Update("extracting", pct, filepath.Base(curFile))
				}
			})
			if err != nil {
				if bar != nil {
					bar.Finish(nil, err, time.Since(start))
				}
				log.Fatalf("extract %s failed: %v", zp, err)
			}
			if deleteArchive {
				_ = os.Remove(zp)
			}
			if bar != nil {
				fmt.Printf("\r\033[K✓ [%d/%d] %s — extracted %d file(s) (%s) (%s)\n",
					i+1, len(zips), filepath.Base(zp), len(res.ExtractedFiles),
					disk.FormatBytes(res.TotalBytes), formatShortDur(time.Since(start)))
			} else {
				log.Printf("  extracted %d file(s) (%s) to %s", len(res.ExtractedFiles), disk.FormatBytes(res.TotalBytes), res.TargetDir)
			}
			for _, f := range res.ExtractedFiles {
				if media.IsVideoFile(f) {
					videoFiles = append(videoFiles, f)
				}
			}
		}
	}

	if !doReencode {
		return
	}

	// Collect video targets directly if target wasn't just a single ZIP file.
	if len(videoFiles) == 0 {
		var err error
		videoFiles, err = collectVideoTargets(targetPath, recursive)
		if err != nil {
			log.Fatalf("resolve target %s: %v", targetPath, err)
		}
	}
	if len(videoFiles) == 0 {
		if st, err := os.Stat(targetPath); err == nil && st.IsDir() && !recursive {
			log.Fatalf("no video files found in %s (pass -r / --recursive to include subdirectories)", targetPath)
		}
		log.Fatalf("no video files found at %s", targetPath)
	}

	files := videoFiles
	caps := media.CheckCapabilities(ctx, cfg.FFmpegBin, cfg.FFprobeBin)
	if progressMode == 2 {
		fmt.Printf("downgoat · %d file(s) · preset=%s · vmaf>=%.1f · min-savings=%.0f%% · audio=%s\n",
			len(files), cfg.QSVPreset, cfg.VMAFTarget, cfg.MinSavingsPercent,
			map[bool]string{true: "opus", false: "copy"}[cfg.ReencodeAudio])
	} else {
		log.Printf("media capabilities: qsv_low_power=%v (%s) libvmaf=%v", caps.QSVLowPower, caps.QSVDetail, caps.LibVMAF)
		log.Printf("processing %d video file(s) (preset=%s, vmaf_target=%.1f, min_savings=%.1f%%, reencode_audio=%v, replace=%v)",
			len(files), cfg.QSVPreset, cfg.VMAFTarget, cfg.MinSavingsPercent, cfg.ReencodeAudio, !keepOriginal)
	}

	var (
		reports    []*media.ProcessReport
		encoded    int
		skipped    int
		rejected   int
		failed     int
		totalSaved int64
	)

	for i, path := range files {
		if ctx.Err() != nil {
			if progressMode == 2 {
				fmt.Printf("\r\033[Kinterrupted after %d/%d files\n", i, len(files))
			} else {
				log.Printf("interrupted; stopping after %d/%d files", i, len(files))
			}
			break
		}

		fileStart := time.Now()
		var report *media.ProcessReport
		var procErr error

		if progressMode == 2 {
			bar := newInlineProgress(i+1, len(files), filepath.Base(path))
			report, procErr = media.ProcessVideoWithOptions(ctx, path, cfg, caps,
				media.ProcessOptions{
					OutputSuffix: suffix,
					KeepOriginal: keepOriginal,
					CopyAudio:    !cfg.ReencodeAudio,
				},
				bar.Update,
				nil,
			)
			bar.Finish(report, procErr, time.Since(fileStart))
		} else {
			log.Printf("=== [%d/%d] %s ===", i+1, len(files), path)
			lastPct := -10.0
			lastStage := ""
			report, procErr = media.ProcessVideoWithOptions(ctx, path, cfg, caps,
				media.ProcessOptions{
					OutputSuffix: suffix,
					KeepOriginal: keepOriginal,
					CopyAudio:    !cfg.ReencodeAudio,
				},
				func(stage string, pct float64, detail string) {
					if stage != lastStage || pct-lastPct >= 5.0 || pct >= 100 {
						log.Printf("[%s %3.0f%%] %s", stage, pct, detail)
						lastStage = stage
						lastPct = pct
					}
				},
				func(msg string) {
					log.Printf("  %s", msg)
				},
			)
			if procErr != nil {
				log.Printf("  ERROR: %v", procErr)
			}
		}

		if report != nil {
			reports = append(reports, report)
			switch report.Status {
			case "encoded":
				encoded++
				totalSaved += report.SavedBytes
			case "skipped":
				skipped++
			case "rejected":
				rejected++
			default:
				failed++
			}
		} else if procErr != nil {
			failed++
		}
	}

	if progressMode == 2 {
		fmt.Printf("Done: %d encoded · %d skipped · %d rejected · %d failed · saved %s\n",
			encoded, skipped, rejected, failed, disk.FormatBytes(uint64(maxInt64(totalSaved, 0))))
	} else {
		log.Printf("=== DONE: encoded=%d skipped=%d rejected=%d failed=%d | total saved=%s ===",
			encoded, skipped, rejected, failed, disk.FormatBytes(uint64(maxInt64(totalSaved, 0))))
	}

	if jsonOut {
		out, _ := json.MarshalIndent(reports, "", "  ")
		fmt.Println(string(out))
	}
	if failed > 0 {
		os.Exit(1)
	}
}

type inlineProgress struct {
	fileIdx       int
	fileTotal     int
	filename      string
	curStage      string
	stageStart    time.Time
	stageBasePct  float64
	vmafResetDone bool
	lastDraw      time.Time
}

func newInlineProgress(idx, total int, filename string) *inlineProgress {
	if len(filename) > 36 {
		filename = filename[:16] + "..." + filename[len(filename)-17:]
	}
	return &inlineProgress{
		fileIdx:   idx,
		fileTotal: total,
		filename:  filename,
	}
}

func (p *inlineProgress) Update(stage string, pct float64, detail string) {
	now := time.Now()
	if stage != p.curStage {
		p.curStage = stage
		p.stageStart = now
		p.stageBasePct = pct
		p.vmafResetDone = false
		p.lastDraw = time.Time{}
	}

	// For verifying stage, normalize VMAF sub-range (15..95%) onto 0..100% for step progress & ETA.
	displayPct := pct
	if stage == "verifying" && pct >= 15 && pct <= 95 {
		if !p.vmafResetDone {
			p.stageStart = now
			p.stageBasePct = 0
			p.vmafResetDone = true
		}
		displayPct = ((pct - 15.0) / 80.0) * 100.0
	}
	if displayPct < 0 {
		displayPct = 0
	}
	if displayPct > 100 {
		displayPct = 100
	}

	if !p.lastDraw.IsZero() && now.Sub(p.lastDraw) < 250*time.Millisecond && displayPct < 100 {
		return
	}
	p.lastDraw = now

	stepNum, stepLabel := 1, "Analyzing"
	switch stage {
	case "extracting":
		stepNum, stepLabel = 1, "Extracting"
	case "analyzing":
		stepNum, stepLabel = 1, "Analyzing"
	case "encoding":
		stepNum, stepLabel = 2, "Encoding "
	case "verifying":
		stepNum, stepLabel = 3, "Verifying"
	}

	etaStr := "--:--"
	elapsed := now.Sub(p.stageStart).Seconds()
	delta := displayPct - p.stageBasePct
	if displayPct >= 100 {
		etaStr = "0s"
	} else if delta >= 0.5 && elapsed >= 2.0 {
		remSec := int64(elapsed * (100.0 - displayPct) / delta)
		if remSec < 0 {
			remSec = 0
		}
		etaStr = formatShortDur(time.Duration(remSec) * time.Second)
	}

	bar := renderBar(displayPct, 20)
	if len(detail) > 28 {
		detail = detail[:27] + "…"
	}
	fmt.Printf("\r\033[K[%d/%d] %s | (%d/3) %s [%s] %5.1f%%  ETA %-7s %s",
		p.fileIdx, p.fileTotal, p.filename, stepNum, stepLabel, bar, displayPct, etaStr, detail)
}

func (p *inlineProgress) Finish(report *media.ProcessReport, err error, elapsed time.Duration) {
	icon := "✓"
	summary := "done"
	if err != nil {
		icon = "✗"
		summary = err.Error()
	} else if report != nil {
		summary = report.Summary
		switch report.Status {
		case "skipped":
			icon = "–"
		case "rejected", "failed":
			icon = "✗"
		}
	}
	fmt.Printf("\r\033[K%s [%d/%d] %s — %s (%s)\n",
		icon, p.fileIdx, p.fileTotal, p.filename, summary, formatShortDur(elapsed))
}

func renderBar(pct float64, width int) string {
	filled := int((pct / 100.0) * float64(width))
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func formatShortDur(d time.Duration) string {
	sec := int64(d.Seconds())
	if sec < 0 {
		sec = 0
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func collectZipTargets(target string, recursive bool) ([]string, error) {
	st, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		if extract.IsZipFile(target) {
			return []string{target}, nil
		}
		return nil, nil
	}
	var zips []string
	if !recursive {
		entries, err := os.ReadDir(target)
		if err != nil {
			return nil, err
		}
		for _, d := range entries {
			if d.IsDir() {
				continue
			}
			p := filepath.Join(target, d.Name())
			if extract.IsZipFile(p) {
				zips = append(zips, p)
			}
		}
		return zips, nil
	}
	err = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if extract.IsZipFile(p) {
			zips = append(zips, p)
		}
		return nil
	})
	return zips, err
}

func collectVideoTargets(target string, recursive bool) ([]string, error) {
	st, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{target}, nil
	}
	isCandidate := func(name, fullPath string) bool {
		low := strings.ToLower(name)
		if strings.Contains(low, ".downgoat.part.") || strings.HasSuffix(low, ".part") {
			return false
		}
		return media.IsVideoFile(fullPath)
	}
	var files []string
	if !recursive {
		entries, err := os.ReadDir(target)
		if err != nil {
			return nil, err
		}
		for _, d := range entries {
			if d.IsDir() {
				continue
			}
			p := filepath.Join(target, d.Name())
			if isCandidate(d.Name(), p) {
				files = append(files, p)
			}
		}
		return files, nil
	}
	err = filepath.WalkDir(target, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		if isCandidate(d.Name(), p) {
			files = append(files, p)
		}
		return nil
	})
	return files, err
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
