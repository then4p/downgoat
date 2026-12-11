package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

var (
	prioOnce   sync.Once
	nicePath   string
	ionicePath string
)

// lowPriorityCmd wraps heavy background media commands with nice -n 15 and ionice -c 3
// (when available on Linux) so encoding and VMAF yield CPU and disk I/O to other services.
func lowPriorityCmd(ctx context.Context, bin string, args ...string) *exec.Cmd {
	prioOnce.Do(func() {
		if runtime.GOOS != "linux" {
			return
		}
		if p, err := exec.LookPath("nice"); err == nil {
			nicePath = p
		}
		if p, err := exec.LookPath("ionice"); err == nil {
			ionicePath = p
		}
	})

	var prefix []string
	if ionicePath != "" {
		prefix = append(prefix, ionicePath, "-c", "3")
	}
	if nicePath != "" {
		prefix = append(prefix, nicePath, "-n", "15")
	}
	if len(prefix) == 0 {
		return exec.CommandContext(ctx, bin, args...)
	}
	fullArgs := make([]string, 0, len(prefix)+len(args))
	fullArgs = append(fullArgs, prefix[1:]...)
	fullArgs = append(fullArgs, bin)
	fullArgs = append(fullArgs, args...)
	return exec.CommandContext(ctx, prefix[0], fullArgs...)
}

var videoExtensions = map[string]bool{
	".mp4":  true,
	".mkv":  true,
	".avi":  true,
	".mov":  true,
	".m4v":  true,
	".ts":   true,
	".m2ts": true,
	".webm": true,
	".mpg":  true,
	".mpeg": true,
	".wmv":  true,
	".flv":  true,
	".vob":  true,
	".ogv":  true,
	".3gp":  true,
}

// IsVideoFile returns true if path has a recognized video extension.
func IsVideoFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return videoExtensions[ext]
}

// Capabilities reports detected ffmpeg/hardware capabilities.
type Capabilities struct {
	FFmpegAvailable  bool   `json:"ffmpeg_available"`
	FFprobeAvailable bool   `json:"ffprobe_available"`
	QSVLowPower      bool   `json:"qsv_low_power"`
	LibVMAF          bool   `json:"libvmaf"`
	QSVDetail        string `json:"qsv_detail,omitempty"`
}

// CheckCapabilities probes ffmpeg, ffprobe, Intel QSV low-power HEVC, and libvmaf support.
func CheckCapabilities(ctx context.Context, ffmpegBin, ffprobeBin string) Capabilities {
	var caps Capabilities
	if _, err := exec.LookPath(ffmpegBin); err == nil {
		caps.FFmpegAvailable = true
	}
	if _, err := exec.LookPath(ffprobeBin); err == nil {
		caps.FFprobeAvailable = true
	}
	if !caps.FFmpegAvailable {
		caps.QSVDetail = "ffmpeg binary not found"
		return caps
	}

	// Check libvmaf filter support.
	out, err := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-filters").CombinedOutput()
	if err == nil && strings.Contains(string(out), "libvmaf") {
		caps.LibVMAF = true
	}

	// Smoke-test Intel QuickSync HEVC low-power encoding on actual hardware.
	cmd := exec.CommandContext(ctx, ffmpegBin,
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=256x144:rate=25:duration=0.2",
		"-vf", "format=nv12",
		"-c:v", "hevc_qsv", "-low_power", "1", "-preset", "medium", "-q:v", "22",
		"-f", "null", "-",
	)
	cmd.Env = append(os.Environ(), "LIBVA_MESSAGING_LEVEL=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		caps.QSVLowPower = true
		caps.QSVDetail = "hevc_qsv -low_power 1 ready"
	} else {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		caps.QSVDetail = "hevc_qsv -low_power 1 unavailable: " + msg
	}

	return caps
}

// VideoStream holds probed metadata for the primary video stream.
type VideoStream struct {
	Index          int     `json:"index"`
	CodecName      string  `json:"codec_name"`
	Profile        string  `json:"profile,omitempty"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	PixFmt         string  `json:"pix_fmt"`
	FieldOrder     string  `json:"field_order,omitempty"`
	BitRate        int64   `json:"bit_rate"`
	FPS            float64 `json:"fps"`
	ColorSpace     string  `json:"color_space,omitempty"`
	ColorTransfer  string  `json:"color_transfer,omitempty"`
	ColorPrimaries string  `json:"color_primaries,omitempty"`
}

// AudioStream holds probed metadata for an audio stream.
type AudioStream struct {
	Ordinal       int    `json:"ordinal"` // 0-based index among audio streams (0:a:Ordinal)
	Index         int    `json:"index"`   // global stream index
	CodecName     string `json:"codec_name"`
	Channels      int    `json:"channels"`
	ChannelLayout string `json:"channel_layout,omitempty"`
	SampleRate    int    `json:"sample_rate"`
	BitRate       int64  `json:"bit_rate"`
	Language      string `json:"language,omitempty"`
	Title         string `json:"title,omitempty"`
	IsDefault     bool   `json:"is_default"`
}

// SubtitleStream holds basic metadata for a subtitle stream.
type SubtitleStream struct {
	Index     int    `json:"index"`
	CodecName string `json:"codec_name"`
	Language  string `json:"language,omitempty"`
}

// MediaInfo is the normalized result of ffprobe.
type MediaInfo struct {
	Path                  string           `json:"path"`
	FormatName            string           `json:"format_name"`
	FileSize              int64            `json:"file_size"`
	Duration              float64          `json:"duration"`
	FormatBitRate         int64            `json:"format_bit_rate"`
	EffectiveVideoBitRate int64            `json:"effective_video_bit_rate"`
	Video                 *VideoStream     `json:"video,omitempty"`
	Audio                 []AudioStream    `json:"audio"`
	Subtitles             []SubtitleStream `json:"subtitles"`
}

type ffprobeOutput struct {
	Format struct {
		FormatName string `json:"format_name"`
		Duration   string `json:"duration"`
		Size       string `json:"size"`
		BitRate    string `json:"bit_rate"`
	} `json:"format"`
	Streams []struct {
		Index          int               `json:"index"`
		CodecType      string            `json:"codec_type"`
		CodecName      string            `json:"codec_name"`
		Profile        string            `json:"profile"`
		Width          int               `json:"width"`
		Height         int               `json:"height"`
		PixFmt         string            `json:"pix_fmt"`
		FieldOrder     string            `json:"field_order"`
		BitRate        string            `json:"bit_rate"`
		AvgFrameRate   string            `json:"avg_frame_rate"`
		RFrameRate     string            `json:"r_frame_rate"`
		ColorSpace     string            `json:"color_space"`
		ColorTransfer  string            `json:"color_transfer"`
		ColorPrimaries string            `json:"color_primaries"`
		Channels       int               `json:"channels"`
		ChannelLayout  string            `json:"channel_layout"`
		SampleRate     string            `json:"sample_rate"`
		Disposition    map[string]int    `json:"disposition"`
		Tags           map[string]string `json:"tags"`
	} `json:"streams"`
}

// Probe runs ffprobe on path and parses format + stream details.
func Probe(ctx context.Context, ffprobeBin, path string) (*MediaInfo, error) {
	cmd := exec.CommandContext(ctx, ffprobeBin,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		path,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffprobe %s: %w (%s)", filepath.Base(path), err, strings.TrimSpace(stderr.String()))
	}

	var raw ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		return nil, fmt.Errorf("parse ffprobe json: %w", err)
	}

	info := &MediaInfo{
		Path:          path,
		FormatName:    raw.Format.FormatName,
		Duration:      parseFloat(raw.Format.Duration),
		FileSize:      parseInt64(raw.Format.Size),
		FormatBitRate: parseInt64(raw.Format.BitRate),
	}
	if info.FileSize == 0 {
		if st, err := os.Stat(path); err == nil {
			info.FileSize = st.Size()
		}
	}
	if info.FormatBitRate == 0 && info.Duration > 0 && info.FileSize > 0 {
		info.FormatBitRate = int64(float64(info.FileSize*8) / info.Duration)
	}

	var totalAudioBitrate int64
	audioOrd := 0
	for _, s := range raw.Streams {
		switch s.CodecType {
		case "video":
			if s.Disposition["attached_pic"] == 1 {
				continue
			}
			if info.Video == nil {
				fps := parseFraction(s.AvgFrameRate)
				if fps <= 0 || fps > 240 {
					fps = parseFraction(s.RFrameRate)
				}
				if fps <= 0 || fps > 240 {
					fps = 30.0
				}
				br := parseInt64(s.BitRate)
				if br == 0 {
					br = parseTagBitrate(s.Tags)
				}
				info.Video = &VideoStream{
					Index:          s.Index,
					CodecName:      strings.ToLower(s.CodecName),
					Profile:        s.Profile,
					Width:          s.Width,
					Height:         s.Height,
					PixFmt:         strings.ToLower(s.PixFmt),
					FieldOrder:     strings.ToLower(s.FieldOrder),
					BitRate:        br,
					FPS:            fps,
					ColorSpace:     s.ColorSpace,
					ColorTransfer:  s.ColorTransfer,
					ColorPrimaries: s.ColorPrimaries,
				}
			}
		case "audio":
			br := parseInt64(s.BitRate)
			if br == 0 {
				br = parseTagBitrate(s.Tags)
			}
			totalAudioBitrate += br
			lang := strings.ToLower(strings.TrimSpace(getTagCI(s.Tags, "language")))
			if lang == "" {
				lang = "und"
			}
			info.Audio = append(info.Audio, AudioStream{
				Ordinal:       audioOrd,
				Index:         s.Index,
				CodecName:     strings.ToLower(s.CodecName),
				Channels:      s.Channels,
				ChannelLayout: strings.ToLower(s.ChannelLayout),
				SampleRate:    int(parseInt64(s.SampleRate)),
				BitRate:       br,
				Language:      lang,
				Title:         getTagCI(s.Tags, "title"),
				IsDefault:     s.Disposition["default"] == 1,
			})
			audioOrd++
		case "subtitle":
			info.Subtitles = append(info.Subtitles, SubtitleStream{
				Index:     s.Index,
				CodecName: strings.ToLower(s.CodecName),
				Language:  strings.ToLower(strings.TrimSpace(getTagCI(s.Tags, "language"))),
			})
		}
	}

	if info.Video != nil {
		if info.Video.BitRate > 0 {
			info.EffectiveVideoBitRate = info.Video.BitRate
		} else if info.FormatBitRate > totalAudioBitrate {
			info.EffectiveVideoBitRate = info.FormatBitRate - totalAudioBitrate
		} else {
			info.EffectiveVideoBitRate = info.FormatBitRate
		}
	}

	return info, nil
}

// VerifyStats holds structural stream counts and duration for post-encode integrity verification.
type VerifyStats struct {
	VideoPackets  int64
	Duration      float64
	AudioCount    int
	SubtitleCount int
}

// ProbeVerifyStats reads video frame/packet count, duration, and stream counts.
// Uses container frame metadata when present (fast on huge remuxes), falling back to -count_packets.
func ProbeVerifyStats(ctx context.Context, ffprobeBin, path string) (VerifyStats, error) {
	var stats VerifyStats

	// Fast path: check nb_frames or MKV NUMBER_OF_FRAMES tag before scanning the whole file.
	if info, err := Probe(ctx, ffprobeBin, path); err == nil {
		stats.Duration = info.Duration
		stats.AudioCount = len(info.Audio)
		stats.SubtitleCount = len(info.Subtitles)
	}

	if out, err := exec.CommandContext(ctx, ffprobeBin,
		"-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=nb_frames:stream_tags=NUMBER_OF_FRAMES",
		"-of", "csv=p=0", path,
	).Output(); err == nil {
		for _, field := range strings.Split(strings.TrimSpace(string(out)), ",") {
			if n := parseInt64(field); n > 0 {
				stats.VideoPackets = n
				break
			}
		}
	}

	// Fallback: count packets directly when container metadata lacks frame count.
	if stats.VideoPackets <= 0 {
		out, err := lowPriorityCmd(ctx, ffprobeBin,
			"-v", "error", "-count_packets", "-select_streams", "v:0",
			"-show_entries", "stream=nb_read_packets", "-of", "csv=p=0", path,
		).Output()
		if err != nil {
			return stats, fmt.Errorf("count video packets: %w", err)
		}
		line := strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0])
		line = strings.TrimRight(line, ",")
		stats.VideoPackets = parseInt64(line)
	}

	if stats.Duration <= 0 {
		out, err := exec.CommandContext(ctx, ffprobeBin,
			"-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", path,
		).Output()
		if err != nil {
			return stats, fmt.Errorf("probe duration: %w", err)
		}
		stats.Duration = parseFloat(strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0]))
	}

	return stats, nil
}

// DurationWithinTolerance verifies output duration matches source within a safe tolerance.
func DurationWithinTolerance(srcDur, dstDur float64, subtitleCount int) bool {
	tol := 0.5
	if srcDur > 600 {
		tol = srcDur * 0.002
	}
	over := tol
	if subtitleCount > 0 {
		over = math.Max(tol, 10.0)
	}
	if (srcDur - dstDur) > tol {
		return false
	}
	if (dstDur - srcDur) > over {
		return false
	}
	return true
}

var idetMultiRe = regexp.MustCompile(`Multi frame detection:\s+TFF:\s*(\d+)\s+BFF:\s*(\d+)\s+Progressive:\s*(\d+)`)

// IsTrulyInterlaced checks field_order and runs ffmpeg's idet filter to distinguish real interlacing from progressive-flagged-interlaced video.
func IsTrulyInterlaced(ctx context.Context, ffmpegBin, path string, info *MediaInfo) bool {
	if info == nil || info.Video == nil {
		return false
	}
	switch info.Video.FieldOrder {
	case "tt", "bb", "tb", "bt":
	default:
		return false
	}

	ss := int(info.Duration * 0.15)
	if ss > 120 {
		ss = 120
	}
	if info.Duration < 25 {
		ss = 0
	}

	cmd := lowPriorityCmd(ctx, ffmpegBin,
		"-nostdin", "-hide_banner",
		"-ss", strconv.Itoa(ss),
		"-i", path,
		"-frames:v", "500",
		"-vf", "idet",
		"-an", "-sn", "-f", "null", "-",
	)
	cmd.Env = append(os.Environ(), "LIBVA_MESSAGING_LEVEL=0")
	out, _ := cmd.CombinedOutput()

	matches := idetMultiRe.FindAllStringSubmatch(string(out), -1)
	if len(matches) == 0 {
		return false
	}
	last := matches[len(matches)-1]
	tff, _ := strconv.Atoi(last[1])
	bff, _ := strconv.Atoi(last[2])
	prog, _ := strconv.Atoi(last[3])

	return (tff+bff) > prog && (tff+bff) >= 50 && (tff > bff*3 || bff > tff*3)
}

func parseFloat(s string) float64 {
	s = strings.TrimSpace(s)
	v, _ := strconv.ParseFloat(s, 64)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func parseInt64(s string) int64 {
	s = strings.TrimSpace(s)
	v, _ := strconv.ParseInt(s, 10, 64)
	return v
}

func parseFraction(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "0/0" {
		return 0
	}
	parts := strings.Split(s, "/")
	if len(parts) == 1 {
		return parseFloat(parts[0])
	}
	num := parseFloat(parts[0])
	den := parseFloat(parts[1])
	if den <= 0 {
		return 0
	}
	return num / den
}

func parseTagBitrate(tags map[string]string) int64 {
	for k, v := range tags {
		kl := strings.ToLower(k)
		if kl == "bps" || strings.HasPrefix(kl, "bps-") {
			if br := parseInt64(v); br > 0 {
				return br
			}
		}
	}
	return 0
}

func getTagCI(tags map[string]string, key string) string {
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func countNonEmptyLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}
