package media

import (
	"context"
	"strings"
	"testing"
)

func TestAnalyzeBBBStyleStreams(t *testing.T) {
	info := &MediaInfo{
		Path:                  "bbb_sunflower_1080p_30fps_normal.mp4",
		Duration:              634.5,
		FileSize:              276_000_000,
		EffectiveVideoBitRate: 3_000_000,
		Video: &VideoStream{
			CodecName: "h264",
			Width:     1920,
			Height:    1080,
			PixFmt:    "yuv420p",
			FPS:       30.0,
			BitRate:   3_000_000,
		},
		Audio: []AudioStream{
			{Ordinal: 0, CodecName: "mp3", Channels: 2, ChannelLayout: "stereo", BitRate: 160_000, Language: "und", IsDefault: true},
			{Ordinal: 1, CodecName: "ac3", Channels: 6, ChannelLayout: "5.1(side)", BitRate: 320_000, Language: "und"},
		},
	}

	plan := Analyze(info)
	if !plan.Video.CandidateForQSV || plan.Video.Action != "encode_hevc_qsv" {
		t.Fatalf("expected h264 to be QSV candidate, got %+v", plan.Video)
	}
	if len(plan.Audio) != 2 {
		t.Fatalf("expected 2 audio decisions, got %d", len(plan.Audio))
	}
	if plan.Audio[0].Action != "encode_opus" || plan.Audio[0].TargetBitrateKbps != 128 {
		t.Fatalf("expected 160k mp3 stereo -> 128k opus, got %+v", plan.Audio[0])
	}
	if plan.Audio[1].Action != "encode_opus" || plan.Audio[1].TargetBitrateKbps != 256 || !plan.Audio[1].NeedsLayoutFix {
		t.Fatalf("expected 320k ac3 5.1(side) -> 256k opus with layout fix, got %+v", plan.Audio[1])
	}
}

func TestAnalyzeAlreadyOptimalSkips(t *testing.T) {
	info := &MediaInfo{
		Path:                  "already_good.mkv",
		Duration:              600,
		FileSize:              150_000_000,
		EffectiveVideoBitRate: 1_800_000,
		Video: &VideoStream{
			CodecName: "hevc",
			Width:     1920,
			Height:    1080,
			PixFmt:    "yuv420p",
			FPS:       24.0,
			BitRate:   1_800_000,
		},
		Audio: []AudioStream{
			{Ordinal: 0, CodecName: "opus", Channels: 2, ChannelLayout: "stereo", BitRate: 128_000, Language: "eng"},
			{Ordinal: 1, CodecName: "aac", Channels: 2, ChannelLayout: "stereo", BitRate: 128_000, Language: "ger"},
		},
	}

	plan := Analyze(info)
	if plan.Video.CandidateForQSV || plan.Video.Action != "copy" {
		t.Fatalf("expected efficient HEVC to copy, got %+v", plan.Video)
	}
	if plan.NeedsAnyWork {
		t.Fatalf("expected NeedsAnyWork=false, got plan=%+v", plan)
	}
}

func TestBuildEncodeArgsIncludesLowPowerAndLayoutFix(t *testing.T) {
	plan := &Plan{
		Video: VideoDecision{Action: "encode_hevc_qsv", Is10Bit: false},
		Audio: []AudioDecision{
			{Ordinal: 0, Action: "encode_opus", TargetBitrateKbps: 128},
			{Ordinal: 1, Action: "encode_opus", TargetBitrateKbps: 256, NeedsLayoutFix: true},
		},
		SubtitleCount: 1,
	}

	args := buildEncodeArgs("in.mp4", "out.part.mkv", plan, nil, false, 20, "veryslow")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-c:v hevc_qsv -low_power 1 -preset veryslow -q:v 20",
		"-c:a:0 libopus -b:a:0 128k",
		"-c:a:1 libopus -b:a:1 256k -filter:a:1 aformat=channel_layouts=7.1|5.1|stereo|mono",
		"-c:s copy",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected args to contain %q, got: %s", want, joined)
		}
	}
}

func TestParseVMAFJSON(t *testing.T) {
	raw := `{
		"frames": [
			{"metrics": {"vmaf": 91.5}},
			{"metrics": {"vmaf": 94.0}},
			{"metrics": {"vmaf": 96.2}},
			{"metrics": {"vmaf": 95.8}}
		],
		"pooled_metrics": {
			"vmaf": {"min": 91.5, "max": 96.2, "mean": 94.375, "harmonic_mean": 94.34}
		}
	}`
	res, ok := parseVMAFJSON([]byte(raw), 5)
	if !ok {
		t.Fatal("expected parseVMAFJSON to succeed")
	}
	if res.Mean != 94.375 || res.HarmonicMean != 94.34 || res.FramesEvaluated != 4 || res.Subsample != 5 {
		t.Fatalf("unexpected parsed VMAFResult: %+v", res)
	}
}

func TestMeetsQualityTargetProtectsFastScenes(t *testing.T) {
	// Strong overall and tail quality -> passes.
	good := VMAFResult{Mean: 95.6, HarmonicMean: 95.5, P5: 91.9, FramesEvaluated: 1000}
	if ok, reason := MeetsQualityTarget(good, 93.0); !ok {
		t.Fatalf("expected good result to pass, got %s", reason)
	}

	// High average, but fast scenes collapse (p5 = 84 < 88) -> rejected.
	badFastScene := VMAFResult{Mean: 94.5, HarmonicMean: 93.8, P5: 84.0, FramesEvaluated: 1000}
	if ok, _ := MeetsQualityTarget(badFastScene, 93.0); ok {
		t.Fatal("expected poor fast-scene p5 VMAF to be rejected")
	}
}

func TestLowPriorityCmdWrapsOnLinux(t *testing.T) {
	cmd := lowPriorityCmd(context.Background(), "ffmpeg", "-version")
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "ffmpeg -version") {
		t.Fatalf("expected wrapped command to invoke ffmpeg -version, got: %s", joined)
	}
}
