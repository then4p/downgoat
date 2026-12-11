package media

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
)

// ProcessReport records the complete analysis, encoding, and VMAF verification results for a video file.
type ProcessReport struct {
	InputPath         string             `json:"input_path"`
	OutputPath        string             `json:"output_path"`
	Status            string             `json:"status"` // "encoded", "skipped", "rejected", "failed"
	Summary           string             `json:"summary"`
	OrigSize          int64              `json:"orig_size"`
	NewSize           int64              `json:"new_size"`
	SavedBytes        int64              `json:"saved_bytes"`
	SavedPercent      float64            `json:"saved_percent"`
	VideoEncoded      bool               `json:"video_encoded"`
	AudioEncodedCount int                `json:"audio_encoded_count"`
	SelectedQ         int                `json:"selected_q,omitempty"`
	Interlaced        bool               `json:"interlaced,omitempty"`
	SampleProbe       *SampleProbeResult `json:"sample_probe,omitempty"`
	FinalVMAF         *VMAFResult        `json:"final_vmaf,omitempty"`
	Plan              *Plan              `json:"plan,omitempty"`
	ElapsedSeconds    float64            `json:"elapsed_seconds"`
}

// StageProgress reports stage name ("analyzing", "encoding", "verifying") and 0..100 progress.
type StageProgress func(stage string, pct float64, detail string)

// ProcessOptions customizes output naming and replacement behavior.
type ProcessOptions struct {
	OutputSuffix string // e.g. "_encoded" -> <stem>_encoded.mkv
	KeepOriginal bool   // if true, never delete/overwrite srcPath
	CopyAudio    bool   // if true, stream-copy all audio tracks verbatim
}

// ProcessVideo inspects a video file, determines if Intel QSV low-power HEVC and/or Opus audio
// re-encoding is beneficial, executes the encode, verifies structural integrity + VMAF + size,
// and atomically swaps the file on success.
func ProcessVideo(
	ctx context.Context,
	srcPath string,
	cfg config.Config,
	caps Capabilities,
	onProgress StageProgress,
	onLog func(string),
) (*ProcessReport, error) {
	return ProcessVideoWithOptions(ctx, srcPath, cfg, caps, ProcessOptions{}, onProgress, onLog)
}

// ProcessVideoWithOptions runs the full media pipeline with configurable output suffix/keep behavior.
func ProcessVideoWithOptions(
	ctx context.Context,
	srcPath string,
	cfg config.Config,
	caps Capabilities,
	opts ProcessOptions,
	onProgress StageProgress,
	onLog func(string),
) (*ProcessReport, error) {
	started := time.Now()
	logf := func(format string, args ...any) {
		if onLog != nil {
			onLog(fmt.Sprintf(format, args...))
		}
	}
	reportProgress := func(stage string, pct float64, detail string) {
		if onProgress != nil {
			onProgress(stage, pct, detail)
		}
	}

	st, err := os.Stat(srcPath)
	if err != nil {
		return nil, fmt.Errorf("stat video: %w", err)
	}

	report := &ProcessReport{
		InputPath:  srcPath,
		OutputPath: srcPath,
		OrigSize:   st.Size(),
		NewSize:    st.Size(),
	}
	defer func() {
		report.ElapsedSeconds = round2(time.Since(started).Seconds())
	}()

	reportProgress("analyzing", 5, "Probing video and audio streams")
	info, err := Probe(ctx, cfg.FFprobeBin, srcPath)
	if err != nil {
		report.Status = "failed"
		report.Summary = err.Error()
		return report, err
	}

	plan := Analyze(info)
	if !cfg.ReencodeAudio || opts.CopyAudio {
		for i := range plan.Audio {
			plan.Audio[i].Action = "copy"
			plan.Audio[i].NeedsLayoutFix = false
			plan.Audio[i].Reason = "audio stream-copied (direct-play compatible)"
		}
		plan.recomputeNeedsWork()
	}
	report.Plan = &plan

	if info.Video == nil {
		report.Status = "skipped"
		report.Summary = "No video stream found"
		return report, nil
	}

	logf("Probed %s: video=%s %dx%d @ %.2ffps (%d kbps), audio=%d track(s), subtitles=%d",
		filepath.Base(srcPath), info.Video.CodecName, info.Video.Width, info.Video.Height,
		info.Video.FPS, info.EffectiveVideoBitRate/1000, len(info.Audio), len(info.Subtitles))

	for _, a := range plan.Audio {
		logf("Audio #%d (%s %dch %s): %s — %s", a.Ordinal, a.Codec, a.Channels, a.Language, a.Action, a.Reason)
	}

	// Evaluate video stream with Intel QSV low-power + VMAF sample probe.
	var interlaced bool
	var selectedQ int
	if plan.Video.CandidateForQSV {
		if !caps.QSVLowPower {
			plan.Video.Action = "copy"
			plan.Video.Reason = "Intel QSV low-power unavailable: " + caps.QSVDetail
			logf("Video copy: %s", plan.Video.Reason)
		} else if !caps.LibVMAF {
			plan.Video.Action = "copy"
			plan.Video.Reason = "libvmaf filter unavailable in ffmpeg (required for quality verification)"
			logf("Video copy: %s", plan.Video.Reason)
		} else {
			reportProgress("analyzing", 20, "Checking interlacing")
			interlaced = IsTrulyInterlaced(ctx, cfg.FFmpegBin, srcPath, info)
			report.Interlaced = interlaced
			if interlaced {
				logf("Detected truly interlaced video -> will apply adaptive bwdif deinterlace")
			}

			reportProgress("analyzing", 40, "Running QSV low-power + VMAF sample probe")
			sampleRes, err := ProbeSampleQuality(ctx, cfg, srcPath, info, interlaced, plan.Video.Is10Bit, onLog)
			if err != nil {
				plan.Video.Action = "copy"
				plan.Video.Reason = fmt.Sprintf("QSV low-power probe failed: %v", err)
				logf("Video copy: %s", plan.Video.Reason)
			} else {
				report.SampleProbe = &sampleRes
				if sampleRes.Passed {
					selectedQ = sampleRes.SelectedQ
					report.SelectedQ = selectedQ
					plan.Video.Action = "encode_hevc_qsv"
					plan.Video.Reason = sampleRes.Reason
					logf("Video encode approved: %s", sampleRes.Reason)
				} else {
					plan.Video.Action = "copy"
					plan.Video.Reason = sampleRes.Reason
					logf("Video copy: %s", sampleRes.Reason)
				}
			}
		}
	} else {
		logf("Video copy: %s", plan.Video.Reason)
	}

	plan.recomputeNeedsWork()
	if !plan.NeedsAnyWork {
		report.Status = "skipped"
		report.Summary = "No beneficial video or audio re-encoding needed (" + plan.Video.Reason + ")"
		logf("Skipping re-encode: %s", report.Summary)
		return report, nil
	}

	// Ensure sufficient disk space before encoding.
	dir := filepath.Dir(srcPath)
	minBuf := uint64(cfg.MinFreeSpaceMB) * 1024 * 1024
	if _, err := disk.CheckSpace(dir, uint64(st.Size()), minBuf); err != nil {
		report.Status = "failed"
		report.Summary = err.Error()
		return report, err
	}

	// Capture source verification stats before encoding.
	reportProgress("analyzing", 85, "Capturing source stream stats")
	srcStats, err := ProbeVerifyStats(ctx, cfg.FFprobeBin, srcPath)
	if err != nil || srcStats.VideoPackets <= 0 {
		msg := fmt.Sprintf("failed to probe source video packets: %v (packets=%d)", err, srcStats.VideoPackets)
		report.Status = "failed"
		report.Summary = msg
		return report, fmt.Errorf("%s", msg)
	}

	// Build full ffmpeg command.
	stem := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	dstPath := filepath.Join(dir, stem+opts.OutputSuffix+".mkv")
	tmpPath := filepath.Join(dir, stem+opts.OutputSuffix+".downgoat.part.mkv")
	_ = os.Remove(tmpPath)

	args := buildEncodeArgs(srcPath, tmpPath, &plan, info.Video, interlaced, selectedQ, cfg.QSVPreset)
	logf("Starting encode -> %s (video=%s, audio_reencode=%d/%d)",
		filepath.Base(dstPath), plan.Video.Action, countAudioEncodes(plan.Audio), len(plan.Audio))

	reportProgress("encoding", 0, fmt.Sprintf("Encoding (%s)", plan.Video.Action))
	if err := runFFmpegWithProgress(ctx, cfg.FFmpegBin, args, info.Duration, func(pct float64) {
		detail := fmt.Sprintf("Encoding %.0f%%", pct)
		if plan.Video.Action == "encode_hevc_qsv" {
			detail = fmt.Sprintf("HEVC QSV Q%d · %.0f%%", selectedQ, pct)
		}
		reportProgress("encoding", pct, detail)
	}); err != nil {
		_ = os.Remove(tmpPath)
		report.Status = "failed"
		report.Summary = err.Error()
		return report, err
	}

	// Step 1: Structural verification (frames, duration, audio count, subtitle count).
	reportProgress("verifying", 10, "Verifying frame count and streams")
	dstStats, err := ProbeVerifyStats(ctx, cfg.FFprobeBin, tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		report.Status = "failed"
		report.Summary = "verify probe failed: " + err.Error()
		return report, err
	}
	if !DurationWithinTolerance(srcStats.Duration, dstStats.Duration, srcStats.SubtitleCount) ||
		dstStats.VideoPackets != srcStats.VideoPackets ||
		dstStats.AudioCount != srcStats.AudioCount ||
		dstStats.SubtitleCount != srcStats.SubtitleCount {
		_ = os.Remove(tmpPath)
		msg := fmt.Sprintf("structural verification failed (packets %d/%d, dur %.2f/%.2f, audio %d/%d, subs %d/%d)",
			srcStats.VideoPackets, dstStats.VideoPackets,
			srcStats.Duration, dstStats.Duration,
			srcStats.AudioCount, dstStats.AudioCount,
			srcStats.SubtitleCount, dstStats.SubtitleCount)
		report.Status = "rejected"
		report.Summary = msg
		logf("Rejected encode: %s", msg)
		return report, nil
	}

	// Step 2: File size savings verification.
	tmpStat, err := os.Stat(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		report.Status = "failed"
		report.Summary = err.Error()
		return report, err
	}
	newSize := tmpStat.Size()
	savedBytes := st.Size() - newSize
	savedPct := (float64(savedBytes) / float64(st.Size())) * 100.0

	minRequiredPct := cfg.MinSavingsPercent
	if plan.Video.Action != "encode_hevc_qsv" {
		// Audio-only re-encode: accept any genuine size reduction (>1%).
		minRequiredPct = 1.0
	}
	if newSize >= st.Size() || savedPct < minRequiredPct {
		_ = os.Remove(tmpPath)
		report.Status = "rejected"
		report.Summary = fmt.Sprintf("insufficient size savings (%.1f%% < %.1f%% minimum; %s -> %s), kept original",
			savedPct, minRequiredPct, disk.FormatBytes(uint64(st.Size())), disk.FormatBytes(uint64(newSize)))
		logf("Rejected encode: %s", report.Summary)
		return report, nil
	}

	// Step 3: Full-file VMAF verification when video was re-encoded.
	if plan.Video.Action == "encode_hevc_qsv" {
		subsample := cfg.VMAFSubsample
		if subsample <= 0 {
			switch {
			case info.Duration <= 60:
				subsample = 1
			case info.Duration <= 900:
				subsample = 5
			default:
				subsample = 10
			}
		}
		is4K := info.Video != nil && info.Video.Height > 1440
		modelLabel := "vmaf_v0.6.1"
		if is4K {
			modelLabel = "vmaf_4k_v0.6.1"
		}
		reportProgress("verifying", 15, fmt.Sprintf("Computing full VMAF (%s, subsample %d)", modelLabel, subsample))
		logf("Running full VMAF verification (model=%s, n_subsample=%d)...", modelLabel, subsample)

		vmafRes, err := MeasureVMAF(ctx, cfg.FFmpegBin, srcPath, tmpPath, subsample, interlaced, plan.Video.Is10Bit, is4K, float64(srcStats.VideoPackets), func(pct float64) {
			// Map 0..100% VMAF progress onto 15..95% of verifying stage.
			stagePct := 15.0 + pct*0.80
			reportProgress("verifying", stagePct, fmt.Sprintf("VMAF (%s) · %.0f%%", modelLabel, pct))
		})
		if err != nil {
			_ = os.Remove(tmpPath)
			report.Status = "failed"
			report.Summary = "final VMAF verification failed: " + err.Error()
			return report, err
		}
		report.FinalVMAF = &vmafRes
		logf("Final VMAF: mean=%.2f, harmonic=%.2f, p5=%.2f, min=%.2f (%d frames evaluated)",
			vmafRes.Mean, vmafRes.HarmonicMean, vmafRes.P5, vmafRes.Min, vmafRes.FramesEvaluated)

		if ok, reason := MeetsQualityTarget(vmafRes, cfg.VMAFTarget); !ok {
			_ = os.Remove(tmpPath)
			report.Status = "rejected"
			report.Summary = fmt.Sprintf("final VMAF rejected (%s) — discarded encode and kept original", reason)
			logf("Rejected encode: %s", report.Summary)
			return report, nil
		}
	}

	// Step 4: Preserve mtime and atomically replace.
	reportProgress("verifying", 95, "Finalizing output file")
	_ = os.Chtimes(tmpPath, st.ModTime(), st.ModTime())
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		report.Status = "failed"
		report.Summary = "atomic rename failed: " + err.Error()
		return report, err
	}
	if !opts.KeepOriginal && dstPath != srcPath {
		_ = os.Remove(srcPath)
	}

	report.OutputPath = dstPath
	report.Status = "encoded"
	report.NewSize = newSize
	report.SavedBytes = savedBytes
	report.SavedPercent = round2(savedPct)
	report.VideoEncoded = plan.Video.Action == "encode_hevc_qsv"
	report.AudioEncodedCount = countAudioEncodes(plan.Audio)

	var parts []string
	if report.VideoEncoded {
		parts = append(parts, fmt.Sprintf("HEVC QSV Q%d", selectedQ))
		if report.FinalVMAF != nil {
			parts = append(parts, fmt.Sprintf("VMAF %.2f", report.FinalVMAF.Mean))
		}
	} else {
		parts = append(parts, "Video copied")
	}
	if report.AudioEncodedCount > 0 {
		parts = append(parts, fmt.Sprintf("Opus (%d track)", report.AudioEncodedCount))
	} else if len(plan.Audio) > 0 {
		parts = append(parts, "Audio copied")
	}
	parts = append(parts, fmt.Sprintf("-%0.1f%% (%s -> %s)",
		savedPct, disk.FormatBytes(uint64(st.Size())), disk.FormatBytes(uint64(newSize))))

	report.Summary = strings.Join(parts, " · ")
	logf("Encode complete: %s", report.Summary)
	reportProgress("verifying", 100, report.Summary)
	return report, nil
}

func buildEncodeArgs(srcPath, dstPath string, plan *Plan, videoInfo *VideoStream, interlaced bool, q int, preset string) []string {
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-noautorotate",
		"-i", srcPath,
		"-map", "0:v:0",
	}

	if len(plan.Audio) > 0 {
		args = append(args, "-map", "0:a")
	}
	if plan.SubtitleCount > 0 {
		args = append(args, "-map", "0:s")
	}

	// Video options.
	if plan.Video.Action == "encode_hevc_qsv" {
		pixFmt := "nv12"
		if plan.Video.Is10Bit {
			pixFmt = "p010le"
		}
		vf := "setfield=prog,format=" + pixFmt
		if interlaced {
			vf = "bwdif=mode=0:parity=-1:deint=1," + vf
		}
		args = append(args,
			"-vf", vf,
			"-c:v", "hevc_qsv",
			"-low_power", "1",
			"-preset", preset,
			"-q:v", strconv.Itoa(q),
		)
		if plan.Video.Is10Bit {
			args = append(args, "-profile:v", "main10")
		}
		// Preserve color/HDR10 signaling when present on source.
		if videoInfo != nil {
			if validColorTag(videoInfo.ColorPrimaries) {
				args = append(args, "-color_primaries", videoInfo.ColorPrimaries)
			}
			if validColorTag(videoInfo.ColorTransfer) {
				args = append(args, "-color_trc", videoInfo.ColorTransfer)
			}
			if validColorTag(videoInfo.ColorSpace) {
				args = append(args, "-colorspace", videoInfo.ColorSpace)
			}
		}
	} else {
		args = append(args, "-c:v", "copy")
	}

	// Audio options (per stream).
	if len(plan.Audio) == 0 {
		args = append(args, "-an")
	} else {
		for _, a := range plan.Audio {
			idx := strconv.Itoa(a.Ordinal)
			if a.Action == "encode_opus" {
				args = append(args,
					"-c:a:"+idx, "libopus",
					"-b:a:"+idx, fmt.Sprintf("%dk", a.TargetBitrateKbps),
				)
				if a.NeedsLayoutFix {
					args = append(args, "-filter:a:"+idx, "aformat=channel_layouts=7.1|5.1|stereo|mono")
				}
			} else {
				args = append(args, "-c:a:"+idx, "copy")
			}
		}
	}

	// Subtitles.
	if plan.SubtitleCount > 0 {
		args = append(args, "-c:s", "copy")
	} else {
		args = append(args, "-sn")
	}

	args = append(args,
		"-max_muxing_queue_size", "99999",
		"-fps_mode", "passthrough",
		"-map_metadata", "0",
		"-map_chapters", "0",
		"-progress", "pipe:1",
		"-nostats",
		dstPath,
	)
	return args
}

func runFFmpegWithProgress(ctx context.Context, ffmpegBin string, args []string, totalDuration float64, onPct func(float64)) error {
	cmd := lowPriorityCmd(ctx, ffmpegBin, args...)
	cmd.Env = append(os.Environ(), "LIBVA_MESSAGING_LEVEL=0")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "out_time_us=") && totalDuration > 0 && onPct != nil {
			us, err := strconv.ParseInt(strings.TrimPrefix(line, "out_time_us="), 10, 64)
			if err == nil && us > 0 {
				pct := (float64(us) / 1_000_000.0 / totalDuration) * 100.0
				if pct > 99.5 {
					pct = 99.5
				}
				onPct(pct)
			}
		}
	}
	_, _ = io.Copy(io.Discard, stdout)

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("ffmpeg encode failed: %w (%s)", err, tailLines(stderr.String(), 8))
	}
	if onPct != nil {
		onPct(100)
	}
	return nil
}

func validColorTag(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s != "" && s != "unknown" && s != "reserved"
}

func countAudioEncodes(audio []AudioDecision) int {
	n := 0
	for _, a := range audio {
		if a.Action == "encode_opus" {
			n++
		}
	}
	return n
}
