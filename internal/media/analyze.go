package media

import (
	"fmt"
	"math"
	"strings"
)

// VideoDecision describes whether and how the video stream should be evaluated/re-encoded.
type VideoDecision struct {
	Codec           string  `json:"codec"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	FPS             float64 `json:"fps"`
	PixFmt          string  `json:"pix_fmt"`
	BitRate         int64   `json:"bit_rate"`
	Is10Bit         bool    `json:"is_10bit"`
	CandidateForQSV bool    `json:"candidate_for_qsv"`
	Action          string  `json:"action"` // "encode_hevc_qsv" or "copy"
	Reason          string  `json:"reason"`
}

// AudioDecision describes per-stream audio analysis and target encoding action.
type AudioDecision struct {
	Ordinal           int    `json:"ordinal"`
	Codec             string `json:"codec"`
	Channels          int    `json:"channels"`
	ChannelLayout     string `json:"channel_layout"`
	BitRate           int64  `json:"bit_rate"`
	Language          string `json:"language"`
	Action            string `json:"action"` // "encode_opus" or "copy"
	TargetBitrateKbps int    `json:"target_bitrate_kbps,omitempty"`
	NeedsLayoutFix    bool   `json:"needs_layout_fix,omitempty"`
	Reason            string `json:"reason"`
}

// Plan captures the stream-level decisions before sample/VMAF probing.
type Plan struct {
	Video         VideoDecision   `json:"video"`
	Audio         []AudioDecision `json:"audio"`
	SubtitleCount int             `json:"subtitle_count"`
	NeedsAnyWork  bool            `json:"needs_any_work"`
}

// Analyze inspects both video and audio streams and produces an encoding plan.
func Analyze(info *MediaInfo) Plan {
	var plan Plan
	if info == nil || info.Video == nil {
		plan.Video.Action = "copy"
		plan.Video.Reason = "no video stream found"
		return plan
	}

	plan.SubtitleCount = len(info.Subtitles)
	plan.Video = analyzeVideo(info)
	plan.Audio = analyzeAudio(info.Audio)
	plan.recomputeNeedsWork()
	return plan
}

func (p *Plan) recomputeNeedsWork() {
	if p.Video.Action == "encode_hevc_qsv" {
		p.NeedsAnyWork = true
		return
	}
	for _, a := range p.Audio {
		if a.Action == "encode_opus" {
			p.NeedsAnyWork = true
			return
		}
	}
	p.NeedsAnyWork = false
}

// HasAudioEncode returns true if at least one audio stream is slated for Opus encoding.
func (p *Plan) HasAudioEncode() bool {
	for _, a := range p.Audio {
		if a.Action == "encode_opus" {
			return true
		}
	}
	return false
}

func analyzeVideo(info *MediaInfo) VideoDecision {
	v := info.Video
	is10Bit := strings.Contains(v.PixFmt, "10") || strings.Contains(v.PixFmt, "12") || strings.Contains(v.PixFmt, "p010")
	dec := VideoDecision{
		Codec:   v.CodecName,
		Width:   v.Width,
		Height:  v.Height,
		FPS:     v.FPS,
		PixFmt:  v.PixFmt,
		BitRate: info.EffectiveVideoBitRate,
		Is10Bit: is10Bit,
		Action:  "copy",
	}

	if info.Duration <= 0.5 || v.Width <= 0 || v.Height <= 0 {
		dec.Reason = "invalid duration or dimensions"
		return dec
	}
	if info.FileSize > 0 && info.FileSize < 256*1024 {
		dec.Reason = "file too small to benefit from re-encoding"
		return dec
	}

	// Compute reasonable efficient-codec bitrate ceiling scaled by resolution and frame rate.
	// Reference: 1080p @ 30fps -> ~4.0 Mbps.
	pixelScale := float64(v.Width*v.Height) / float64(1920*1080)
	if pixelScale < 0.2 {
		pixelScale = 0.2
	}
	fpsScale := 1.0
	if v.FPS > 30.5 {
		fpsScale = math.Pow(v.FPS/30.0, 0.7)
	}
	efficientCeilingBps := int64(4_000_000 * pixelScale * fpsScale)
	if efficientCeilingBps < 1_000_000 {
		efficientCeilingBps = 1_000_000
	}

	switch v.CodecName {
	case "hevc", "h265", "av1":
		if dec.BitRate > 0 && dec.BitRate > efficientCeilingBps {
			dec.CandidateForQSV = true
			dec.Action = "encode_hevc_qsv"
			dec.Reason = fmt.Sprintf("high-bitrate %s (%d kbps > %d kbps ceiling): testing HEVC QSV low-power",
				v.CodecName, dec.BitRate/1000, efficientCeilingBps/1000)
		} else {
			dec.CandidateForQSV = false
			dec.Action = "copy"
			dec.Reason = fmt.Sprintf("already efficiently encoded as %s (%d kbps)", v.CodecName, dec.BitRate/1000)
		}
	default:
		dec.CandidateForQSV = true
		dec.Action = "encode_hevc_qsv"
		dec.Reason = fmt.Sprintf("source codec %s (%dx%d @ %.1ffps, %d kbps) is candidate for HEVC QSV low-power",
			v.CodecName, v.Width, v.Height, v.FPS, dec.BitRate/1000)
	}
	return dec
}

// analyzeAudio inspects every audio stream and picks Opus vs stream-copy decisions.
func analyzeAudio(streams []AudioStream) []AudioDecision {
	decisions := make([]AudioDecision, 0, len(streams))
	seenEng := false

	for _, a := range streams {
		ch := a.Channels
		if ch <= 0 {
			ch = 2
		}

		// Target Opus bitrate by channel count & language/role.
		targetKbps := targetOpusKbps(ch, a.Language, a.IsDefault, len(streams), &seenEng)
		targetBps := int64(targetKbps) * 1000

		dec := AudioDecision{
			Ordinal:           a.Ordinal,
			Codec:             a.CodecName,
			Channels:          ch,
			ChannelLayout:     a.ChannelLayout,
			BitRate:           a.BitRate,
			Language:          a.Language,
			TargetBitrateKbps: targetKbps,
			Action:            "copy",
		}

		codec := a.CodecName
		switch {
		case strings.HasPrefix(codec, "pcm_") || codec == "flac" || codec == "alac" || codec == "truehd" || codec == "mlp" || codec == "wavpack":
			dec.Action = "encode_opus"
			dec.Reason = fmt.Sprintf("lossless/uncompressed %s (%dch) -> Opus %dk", codec, ch, targetKbps)

		case codec == "ac3" || codec == "eac3" || codec == "dts" || codec == "dca" || codec == "mp2" || codec == "mp1" || codec == "wmav1" || codec == "wmav2":
			if a.BitRate == 0 || a.BitRate > int64(float64(targetBps)*1.10) {
				dec.Action = "encode_opus"
				dec.Reason = fmt.Sprintf("legacy %s (%dch, %d kbps) -> Opus %dk", codec, ch, a.BitRate/1000, targetKbps)
			} else {
				dec.Action = "copy"
				dec.Reason = fmt.Sprintf("%s already low bitrate (%d kbps <= %dk)", codec, a.BitRate/1000, targetKbps)
			}

		case codec == "mp3":
			if a.BitRate == 0 || a.BitRate > int64(float64(targetBps)*1.15) {
				dec.Action = "encode_opus"
				dec.Reason = fmt.Sprintf("mp3 (%dch, %d kbps) -> Opus %dk", ch, a.BitRate/1000, targetKbps)
			} else {
				dec.Action = "copy"
				dec.Reason = fmt.Sprintf("mp3 already compact (%d kbps)", a.BitRate/1000)
			}

		case codec == "aac" || codec == "vorbis":
			if a.BitRate > int64(float64(targetBps)*1.40) {
				dec.Action = "encode_opus"
				dec.Reason = fmt.Sprintf("high-bitrate %s (%dch, %d kbps) -> Opus %dk", codec, ch, a.BitRate/1000, targetKbps)
			} else {
				dec.Action = "copy"
				dec.Reason = fmt.Sprintf("already efficient %s (%dch, %d kbps)", codec, ch, a.BitRate/1000)
			}

		case codec == "opus":
			if a.BitRate > int64(float64(targetBps)*1.50) {
				dec.Action = "encode_opus"
				dec.Reason = fmt.Sprintf("oversized opus (%dch, %d kbps) -> Opus %dk", ch, a.BitRate/1000, targetKbps)
			} else {
				dec.Action = "copy"
				dec.Reason = fmt.Sprintf("already opus (%dch, %d kbps)", ch, a.BitRate/1000)
			}

		default:
			if a.BitRate > int64(float64(targetBps)*1.30) {
				dec.Action = "encode_opus"
				dec.Reason = fmt.Sprintf("%s (%dch, %d kbps) -> Opus %dk", codec, ch, a.BitRate/1000, targetKbps)
			} else {
				dec.Action = "copy"
				dec.Reason = fmt.Sprintf("keep %s (%dch)", codec, ch)
			}
		}

		// libopus rejects channel layouts like "5.1(side)" unless normalized via aformat.
		if dec.Action == "encode_opus" && needsOpusLayoutNormalization(ch, a.ChannelLayout) {
			dec.NeedsLayoutFix = true
		}

		decisions = append(decisions, dec)
	}

	return decisions
}

func targetOpusKbps(ch int, lang string, isDefault bool, totalTracks int, seenEng *bool) int {
	switch {
	case ch <= 1:
		return 64
	case ch == 2:
		if totalTracks == 1 || isDefault {
			if lang == "eng" {
				*seenEng = true
			}
			return 128
		}
		if lang == "eng" && !*seenEng {
			*seenEng = true
			return 128
		}
		if lang == "ger" || lang == "deu" {
			return 128
		}
		return 96
	case ch <= 4:
		return 192
	case ch <= 6:
		return 256
	default:
		return 384
	}
}

func needsOpusLayoutNormalization(ch int, layout string) bool {
	if ch <= 2 {
		return false
	}
	l := strings.ToLower(strings.TrimSpace(layout))
	if l == "" {
		return true
	}
	return strings.Contains(l, "side") || (l != "5.1" && l != "7.1" && l != "quad" && l != "3.0" && l != "4.0")
}
