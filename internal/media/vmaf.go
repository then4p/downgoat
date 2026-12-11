package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"downgoat/internal/config"
)

// VMAFResult holds quality scores from libvmaf.
type VMAFResult struct {
	Mean            float64 `json:"mean"`
	HarmonicMean    float64 `json:"harmonic_mean"`
	Min             float64 `json:"min"`
	P5              float64 `json:"p5"`
	FramesEvaluated int     `json:"frames_evaluated"`
	Subsample       int     `json:"subsample"`
}

// SampleProbeResult summarizes the VMAF-guided Q-value probe.
type SampleProbeResult struct {
	SelectedQ             int           `json:"selected_q"`
	SampleVMAF            VMAFResult    `json:"sample_vmaf"`
	ProjectedVideoBitRate int64         `json:"projected_video_bit_rate"`
	ProjectedSavingsPct   float64       `json:"projected_savings_pct"`
	Attempts              []ProbeTrial  `json:"attempts"`
	Passed                bool          `json:"passed"`
	Reason                string        `json:"reason"`
}

// ProbeTrial records a single Q-value sample attempt.
type ProbeTrial struct {
	Q               int     `json:"q"`
	VMAFMean        float64 `json:"vmaf_mean"`
	VMAFHarmonic    float64 `json:"vmaf_harmonic"`
	SampleBitRate   int64   `json:"sample_bit_rate"`
	EstSavingsPct   float64 `json:"est_savings_pct"`
}

type vmafJSONLog struct {
	Frames []struct {
		Metrics struct {
			VMAF float64 `json:"vmaf"`
		} `json:"metrics"`
	} `json:"frames"`
	PooledMetrics struct {
		VMAF struct {
			Min          float64 `json:"min"`
			Max          float64 `json:"max"`
			Mean         float64 `json:"mean"`
			HarmonicMean float64 `json:"harmonic_mean"`
		} `json:"vmaf"`
	} `json:"pooled_metrics"`
}

var vmafStderrRe = regexp.MustCompile(`VMAF score:\s*([0-9]+(?:\.[0-9]+)?)`)

// MeasureVMAF computes libvmaf score comparing distPath (encoded) against refPath (original).
// If refDeinterlace is true, bwdif is applied to the reference stream to match the deinterlaced output.
// For 4K (>1440p), uses Netflix's official vmaf_4k_v0.6.1 model automatically.
func MeasureVMAF(ctx context.Context, ffmpegBin, refPath, distPath string, subsample int, refDeinterlace bool, is10Bit bool, is4K bool, totalDuration float64, onPct func(float64)) (VMAFResult, error) {
	if subsample < 1 {
		subsample = 1
	}

	tmpDir, err := os.MkdirTemp("", "downgoat-vmaf-*")
	if err != nil {
		return VMAFResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	logPath := filepath.Join(tmpDir, "vmaf.json")
	threads := runtime.NumCPU()
	if threads < 1 {
		threads = 1
	}
	if threads > 8 {
		threads = 8
	}

	pixFmt := "yuv420p"
	if is10Bit {
		pixFmt = "yuv420p10le"
	}

	// Align strictly by frame index N on a common timebase (1/1000) so container timebase
	// rounding differences (e.g. MP4 1/30000 vs MKV 1/1000) never cause 1-frame framesync shifts.
	distChain := fmt.Sprintf("[0:v:0]settb=1/1000,setpts=N,format=%s[dist]", pixFmt)
	refFilter := "settb=1/1000,setpts=N"
	if refDeinterlace {
		refFilter = "bwdif=mode=0:parity=-1:deint=1,setfield=prog," + refFilter
	}
	refChain := fmt.Sprintf("[1:v:0]%s,format=%s[ref]", refFilter, pixFmt)

	// Escape colons/backslashes in logPath for ffmpeg filter args.
	escapedLog := strings.ReplaceAll(logPath, "\\", "\\\\")
	escapedLog = strings.ReplaceAll(escapedLog, ":", "\\:")

	modelOpt := ""
	if is4K {
		modelOpt = "model=version=vmaf_4k_v0.6.1:"
	}
	vmafFilter := fmt.Sprintf(
		"%s;%s;[dist][ref]libvmaf=%slog_fmt=json:log_path='%s':n_threads=%d:n_subsample=%d",
		distChain, refChain, modelOpt, escapedLog, threads, subsample,
	)

	cmd := lowPriorityCmd(ctx, ffmpegBin,
		"-nostdin", "-hide_banner",
		"-i", distPath,
		"-i", refPath,
		"-lavfi", vmafFilter,
		"-an", "-sn", "-dn",
		"-progress", "pipe:1", "-nostats",
		"-f", "null", "-",
	)
	cmd.Env = append(os.Environ(), "LIBVA_MESSAGING_LEVEL=0")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return VMAFResult{}, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return VMAFResult{}, fmt.Errorf("start libvmaf: %w", err)
	}

	// Note: because we set settb=1/1000,setpts=N, out_time_us reflects frame count * 1000us.
	// Using totalFrames estimate (or raw frame= line) gives accurate 0..100% progress.
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "frame=") && totalDuration > 0 && onPct != nil {
			// totalDuration here holds expected total frames when > 0 for frame-indexed VMAF.
			if fr, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "frame=")), 64); err == nil && fr > 0 {
				pct := (fr / totalDuration) * 100.0
				if pct > 99.5 {
					pct = 99.5
				}
				onPct(pct)
			}
		}
	}
	_, _ = io.Copy(io.Discard, stdout)

	if err := cmd.Wait(); err != nil {
		return VMAFResult{}, fmt.Errorf("libvmaf failed: %w (%s)", err, tailLines(stderr.String(), 6))
	}
	if onPct != nil {
		onPct(100)
	}

	res := VMAFResult{Subsample: subsample}

	// Prefer structured JSON log.
	if data, err := os.ReadFile(logPath); err == nil && len(data) > 0 {
		if parsed, ok := parseVMAFJSON(data, subsample); ok {
			return parsed, nil
		}
	}

	// Fallback to stderr score line.
	if m := vmafStderrRe.FindStringSubmatch(stderr.String()); len(m) == 2 {
		v, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			res.Mean = v
			res.HarmonicMean = v
			res.Min = v
			res.P5 = v
			return res, nil
		}
	}

	return VMAFResult{}, fmt.Errorf("libvmaf produced no parseable score")
}

func parseVMAFJSON(data []byte, subsample int) (VMAFResult, bool) {
	var parsed vmafJSONLog
	if err := json.Unmarshal(data, &parsed); err != nil {
		return VMAFResult{}, false
	}
	if parsed.PooledMetrics.VMAF.Mean <= 0 && len(parsed.Frames) == 0 {
		return VMAFResult{}, false
	}

	res := VMAFResult{
		Mean:            parsed.PooledMetrics.VMAF.Mean,
		HarmonicMean:    parsed.PooledMetrics.VMAF.HarmonicMean,
		Min:             parsed.PooledMetrics.VMAF.Min,
		FramesEvaluated: len(parsed.Frames),
		Subsample:       subsample,
	}

	if len(parsed.Frames) > 0 {
		scores := make([]float64, 0, len(parsed.Frames))
		sum := 0.0
		for _, f := range parsed.Frames {
			scores = append(scores, f.Metrics.VMAF)
			sum += f.Metrics.VMAF
		}
		sort.Float64s(scores)
		if res.Mean <= 0 {
			res.Mean = sum / float64(len(scores))
		}
		if res.Min <= 0 {
			res.Min = scores[0]
		}
		p5Idx := int(math.Floor(float64(len(scores)) * 0.05))
		if p5Idx >= len(scores) {
			p5Idx = len(scores) - 1
		}
		res.P5 = scores[p5Idx]
	} else {
		res.P5 = res.Min
	}
	if res.HarmonicMean <= 0 {
		res.HarmonicMean = res.Mean
	}
	return res, true
}

// MeetsQualityTarget checks both overall visual quality (mean) and worst/fast-scene
// tail quality (harmonic mean and 5th-percentile frame score) so fast action scenes
// cannot degrade while average VMAF looks high.
func MeetsQualityTarget(v VMAFResult, target float64) (bool, string) {
	if v.Mean < target {
		return false, fmt.Sprintf("mean VMAF %.2f < target %.1f", v.Mean, target)
	}
	harmFloor := target - 1.0
	if v.HarmonicMean > 0 && v.HarmonicMean < harmFloor {
		return false, fmt.Sprintf("harmonic VMAF %.2f < floor %.1f (scene quality dips)", v.HarmonicMean, harmFloor)
	}
	p5Floor := target - 5.0
	if v.FramesEvaluated > 0 && v.P5 < p5Floor {
		return false, fmt.Sprintf("fast-scene p5 VMAF %.2f < floor %.1f (mean %.2f)", v.P5, p5Floor, v.Mean)
	}
	return true, ""
}

// ProbeSampleQuality extracts short representative clips, tests Intel QSV low-power HEVC
// across candidate Q values, and measures VMAF to find an indistinguishable yet smaller Q.
func ProbeSampleQuality(
	ctx context.Context,
	cfg config.Config,
	srcPath string,
	info *MediaInfo,
	interlaced bool,
	is10Bit bool,
	onLog func(string),
) (SampleProbeResult, error) {
	var result SampleProbeResult

	tmpDir, err := os.MkdirTemp("", "downgoat-sample-*")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(tmpDir)

	// Pick representative clip timestamps.
	type segment struct {
		start float64
		dur   float64
	}
	var segs []segment
	if info.Duration <= 35 {
		dur := info.Duration
		if dur > 12 {
			dur = 12
		}
		segs = []segment{{start: 0, dur: dur}}
	} else {
		clipDur := 6.0
		fracs := []float64{0.20, 0.50, 0.78}
		for _, f := range fracs {
			st := info.Duration * f
			if st+clipDur > info.Duration-1 {
				st = math.Max(0, info.Duration-clipDur-1)
			}
			segs = append(segs, segment{start: st, dur: clipDur})
		}
	}

	// Extract lossless frame-exact reference clips once so every Q trial aligns 100% identically.
	refClips := make([]string, 0, len(segs))
	var totalSampleDur float64

	refPixFmt := "yuv420p"
	if is10Bit {
		refPixFmt = "yuv420p10le"
	}
	refVF := "setfield=prog,format=" + refPixFmt
	if interlaced {
		refVF = "bwdif=mode=0:parity=-1:deint=1," + refVF
	}

	for i, seg := range segs {
		clipPath := filepath.Join(tmpDir, fmt.Sprintf("ref_%d.mkv", i))
		cmd := lowPriorityCmd(ctx, cfg.FFmpegBin,
			"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
			"-noautorotate",
			"-ss", fmt.Sprintf("%.2f", seg.start),
			"-i", srcPath,
			"-t", fmt.Sprintf("%.2f", seg.dur),
			"-map", "0:v:0", "-an", "-sn", "-dn",
			"-vf", refVF,
			"-c:v", "libx264", "-crf", "0", "-preset", "ultrafast",
			clipPath,
		)
		cmd.Env = append(os.Environ(), "LIBVA_MESSAGING_LEVEL=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return result, fmt.Errorf("extract sample clip %d: %w (%s)", i, err, tailLines(stderr.String(), 4))
		}
		refClips = append(refClips, clipPath)
		totalSampleDur += seg.dur
	}

	evaluateQ := func(q int) (ProbeTrial, VMAFResult, error) {
		var totalBytes int64
		var weightedMean, weightedHarmonic, minScore, sumP5 float64
		var totalFrames int

		qsvPixFmt := "nv12"
		if is10Bit {
			qsvPixFmt = "p010le"
		}

		for i, refClip := range refClips {
			encClip := filepath.Join(tmpDir, fmt.Sprintf("q%d_%d.mkv", q, i))
			args := []string{
				"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
				"-i", refClip,
				"-vf", "format=" + qsvPixFmt,
				"-c:v", "hevc_qsv", "-low_power", "1",
				"-preset", cfg.QSVPreset,
				"-q:v", strconv.Itoa(q),
			}
			if is10Bit {
				args = append(args, "-profile:v", "main10")
			}
			args = append(args, "-an", "-sn", encClip)

			cmd := lowPriorityCmd(ctx, cfg.FFmpegBin, args...)
			cmd.Env = append(os.Environ(), "LIBVA_MESSAGING_LEVEL=0")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				return ProbeTrial{}, VMAFResult{}, fmt.Errorf("hevc_qsv low-power Q=%d failed: %w (%s)", q, err, tailLines(stderr.String(), 5))
			}

			if st, err := os.Stat(encClip); err == nil {
				totalBytes += st.Size()
			}

			// Evaluate VMAF on sample clip (subsample=2 for crisp speed & accuracy on 6s clips).
			is4K := info.Video != nil && info.Video.Height > 1440
			vr, err := MeasureVMAF(ctx, cfg.FFmpegBin, refClip, encClip, 2, false, is10Bit, is4K, 0, nil)
			_ = os.Remove(encClip)
			if err != nil {
				return ProbeTrial{}, VMAFResult{}, err
			}

			w := float64(vr.FramesEvaluated)
			if w <= 0 {
				w = 1
			}
			weightedMean += vr.Mean * w
			weightedHarmonic += vr.HarmonicMean * w
			sumP5 += vr.P5 * w
			totalFrames += int(w)
			if i == 0 || vr.Min < minScore {
				minScore = vr.Min
			}
		}

		avgVMAF := VMAFResult{
			Mean:            weightedMean / float64(totalFrames),
			HarmonicMean:    weightedHarmonic / float64(totalFrames),
			Min:             minScore,
			P5:              sumP5 / float64(totalFrames),
			FramesEvaluated: totalFrames,
			Subsample:       2,
		}

		sampleBps := int64(0)
		if totalSampleDur > 0 {
			sampleBps = int64(float64(totalBytes*8) / totalSampleDur)
		}
		estSavings := 0.0
		if info.EffectiveVideoBitRate > 0 {
			estSavings = (1.0 - float64(sampleBps)/float64(info.EffectiveVideoBitRate)) * 100.0
		}

		trial := ProbeTrial{
			Q:             q,
			VMAFMean:      round2(avgVMAF.Mean),
			VMAFHarmonic:  round2(avgVMAF.HarmonicMean),
			SampleBitRate: sampleBps,
			EstSavingsPct: round2(estSavings),
		}
		result.Attempts = append(result.Attempts, trial)
		if onLog != nil {
			onLog(fmt.Sprintf("sample probe Q=%d: VMAF=%.2f (harmonic=%.2f, p5=%.2f), est bitrate=%d kbps (est savings %.1f%%)",
				q, avgVMAF.Mean, avgVMAF.HarmonicMean, avgVMAF.P5, sampleBps/1000, estSavings))
		}
		return trial, avgVMAF, nil
	}

	// Start at configured initial Q (default 20).
	q := cfg.QSVInitialQ
	bestTrial, bestVMAF, err := evaluateQ(q)
	if err != nil {
		return result, err
	}

	foundPassing, failReason := MeetsQualityTarget(bestVMAF, cfg.VMAFTarget)

	if foundPassing {
		// Climb Q (higher compression) while quality remains safely above target (including fast-scene p5).
		// On high-bitrate 4K remuxes, Q=20 can exceed source bitrate at VMAF ~98, so adaptive steps (+4/+2
		// with midpoint refinement if an aggressive step overshoots) find the true sweet spot quickly.
		stepUpTarget := cfg.VMAFTarget + 0.5
		curQ := bestTrial.Q
		for iter := 0; iter < 6; iter++ {
			needMoreSavings := bestTrial.EstSavingsPct < cfg.MinSavingsPercent+5.0
			hugeHeadroom := bestVMAF.Mean >= cfg.VMAFTarget+2.5 && bestVMAF.P5 >= cfg.VMAFTarget-1.0
			if !needMoreSavings && !hugeHeadroom {
				break
			}
			if curQ >= cfg.QSVMaxQ {
				break
			}

			step := 2
			if bestVMAF.Mean >= cfg.VMAFTarget+3.5 && bestTrial.EstSavingsPct < cfg.MinSavingsPercent {
				step = 4
			}
			nextQ := curQ + step
			if nextQ > cfg.QSVMaxQ {
				nextQ = cfg.QSVMaxQ
			}
			if nextQ == curQ {
				break
			}

			tr, vr, err := evaluateQ(nextQ)
			if err != nil {
				break
			}
			if ok, _ := MeetsQualityTarget(vr, stepUpTarget); ok {
				bestTrial = tr
				bestVMAF = vr
				curQ = nextQ
				continue
			}

			// Overshot quality floor with a +4 jump: test the midpoint (curQ + 2).
			if step == 4 && curQ+2 < nextQ {
				midQ := curQ + 2
				if mtr, mvr, merr := evaluateQ(midQ); merr == nil {
					if ok, _ := MeetsQualityTarget(mvr, stepUpTarget); ok {
						bestTrial = mtr
						bestVMAF = mvr
					}
				}
			}
			break
		}
	} else {
		// Quality below target (mean or fast-scene p5) -> lower Q (higher quality) until target is reached.
		for _, delta := range []int{3, 6} {
			nextQ := q - delta
			if nextQ < cfg.QSVMinQ {
				nextQ = cfg.QSVMinQ
			}
			if nextQ == bestTrial.Q {
				break
			}
			tr, vr, err := evaluateQ(nextQ)
			if err != nil {
				return result, err
			}
			bestTrial = tr
			bestVMAF = vr
			if ok, reason := MeetsQualityTarget(vr, cfg.VMAFTarget); ok {
				foundPassing = true
				failReason = ""
				break
			} else {
				failReason = reason
			}
			if nextQ == cfg.QSVMinQ {
				break
			}
		}
	}

	result.SelectedQ = bestTrial.Q
	result.SampleVMAF = bestVMAF
	result.ProjectedVideoBitRate = bestTrial.SampleBitRate
	result.ProjectedSavingsPct = bestTrial.EstSavingsPct

	if !foundPassing {
		result.Passed = false
		result.Reason = fmt.Sprintf("even at Q=%d, sample failed quality target (%s)", bestTrial.Q, failReason)
		return result, nil
	}

	// Reject early if sample bitrate is clearly larger than original video bitrate.
	if info.EffectiveVideoBitRate > 0 && bestTrial.SampleBitRate > int64(float64(info.EffectiveVideoBitRate)*1.05) {
		result.Passed = false
		result.Reason = fmt.Sprintf("Q=%d (VMAF %.2f) would increase video bitrate (%d -> %d kbps)",
			bestTrial.Q, bestVMAF.Mean, info.EffectiveVideoBitRate/1000, bestTrial.SampleBitRate/1000)
		return result, nil
	}

	result.Passed = true
	result.Reason = fmt.Sprintf("selected Q=%d (sample VMAF %.2f >= %.1f, est %.1f%% video savings)",
		bestTrial.Q, bestVMAF.Mean, cfg.VMAFTarget, bestTrial.EstSavingsPct)
	return result, nil
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func tailLines(s string, maxLines int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) <= maxLines {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(strings.Join(lines[len(lines)-maxLines:], "\n"))
}
