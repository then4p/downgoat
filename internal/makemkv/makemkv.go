package makemkv

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// StreamInfo describes a single video, audio, or subtitle stream parsed from SINFO.
type StreamInfo struct {
	ID         int    `json:"id"`
	Type       string `json:"type"`                  // "Video", "Audio", "Subtitles"
	Codec      string `json:"codec,omitempty"`       // e.g. "Mpeg4", "DTS-HD MA", "AC3"
	Language   string `json:"language,omitempty"`    // e.g. "eng", "hun"
	Resolution string `json:"resolution,omitempty"`  // e.g. "1920x1080"
}

// TitleInfo describes a single title discovered on an optical disc.
type TitleInfo struct {
	ID              int          `json:"id"`
	Name            string       `json:"name"`
	Chapters        int          `json:"chapters"`
	Duration        string       `json:"duration"`
	DurationSec     int          `json:"duration_sec"`
	SizeHuman       string       `json:"size_human,omitempty"`
	SizeBytes       int64        `json:"size_bytes"`
	SourceFile      string       `json:"source_file,omitempty"`
	SegmentsCount   int          `json:"segments_count,omitempty"`
	SegmentsMap     string       `json:"segments_map,omitempty"`
	OutputFile      string       `json:"output_file,omitempty"`
	Comment         string       `json:"comment,omitempty"`
	Streams         []StreamInfo `json:"streams,omitempty"`
	TrackSummary    string       `json:"track_summary,omitempty"`
	Recommended     bool         `json:"recommended,omitempty"`
	Selected        bool         `json:"selected,omitempty"`
	SelectionReason string       `json:"selection_reason,omitempty"`
}

// DiscInfo holds disc-level metadata and all discovered titles from `makemkvcon -r info`.
type DiscInfo struct {
	Device      string      `json:"device"`
	DiscType    string      `json:"disc_type,omitempty"`
	DiscName    string      `json:"disc_name,omitempty"`
	VolumeName  string      `json:"volume_name,omitempty"`
	MinLength   int         `json:"min_length"`
	Titles      []TitleInfo `json:"titles"`
}

// DisplayName returns the best human-readable movie/disc name available.
func (d *DiscInfo) DisplayName(fallback string) string {
	for _, s := range []string{d.DiscName, d.VolumeName, fallback} {
		if cleaned := strings.TrimSpace(s); cleaned != "" {
			return cleaned
		}
	}
	return "Untitled_Disc"
}

// ProgressCallback reports MakeMKV progress (0..100), stage detail, bytes written, and speed.
type ProgressCallback func(pct float64, detail string, bytesWritten int64, speedBps int64, etaSec int64)

// SyncKey writes or updates app_Key in $HOME/.MakeMKV/settings.conf when key is non-empty.
func SyncKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return fmt.Errorf("resolve home dir for MakeMKV settings: %w", err)
	}
	dir := filepath.Join(home, ".MakeMKV")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	confPath := filepath.Join(dir, "settings.conf")

	var lines []string
	if existing, err := os.ReadFile(confPath); err == nil {
		for _, line := range strings.Split(strings.TrimRight(string(existing), "\n"), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "app_Key") {
				continue
			}
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	lines = append(lines, fmt.Sprintf(`app_Key = "%s"`, strings.ReplaceAll(key, `"`, "")))
	content := strings.Join(lines, "\n") + "\n"

	tmp := confPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	return os.Rename(tmp, confPath)
}

// CheckCapability verifies that makemkvcon is installed and attempts to detect its version string.
func CheckCapability(ctx context.Context, bin string) (bool, string) {
	if bin == "" {
		bin = "makemkvcon"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return false, fmt.Sprintf("%s not found in PATH", bin)
	}
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// `info disc:9999` exits quickly and prints MakeMKV version in MSG:1005.
	out, _ := exec.CommandContext(tctx, path, "-r", "--cache=1", "info", "disc:9999").CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "MSG:") {
			fields := ParseRobotFields(strings.TrimPrefix(line, "MSG:"))
			if len(fields) >= 4 && strings.Contains(fields[3], "MakeMKV") {
				return true, fields[3]
			}
		}
	}
	return true, path
}

// ScanDisc inspects an optical disc using `makemkvcon -r info` and returns parsed disc and title metadata.
func ScanDisc(
	ctx context.Context,
	bin string,
	device string,
	minLengthSec int,
	onProgress func(pct float64, detail string),
	onLog func(string),
) (*DiscInfo, error) {
	if bin == "" {
		bin = "makemkvcon"
	}
	if minLengthSec < 0 {
		minLengthSec = 0
	}
	source := formatSource(device)
	args := []string{
		"-r",
		"--progress=-same",
		"--cache=1",
		fmt.Sprintf("--minlength=%d", minLengthSec),
		"info",
		source,
	}

	if onLog != nil {
		onLog(fmt.Sprintf("Running: %s %s", bin, strings.Join(args, " ")))
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("makemkvcon stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("makemkvcon stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}

	var stderrLines []string
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			txt := strings.TrimSpace(sc.Text())
			if txt != "" {
				stderrLines = append(stderrLines, txt)
			}
		}
	}()

	parser := newRobotParser(device, minLengthSec)
	var lastErrMsg string

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		ev := parser.Feed(line)
		if ev.LogMsg != "" {
			if onLog != nil {
				onLog(ev.LogMsg)
			}
			low := strings.ToLower(ev.LogMsg)
			if strings.Contains(low, "failed") || strings.Contains(low, "error") || strings.Contains(low, "expired") || strings.Contains(low, "too old") {
				lastErrMsg = ev.LogMsg
			}
		}
		if ev.HasProgress && onProgress != nil {
			onProgress(ev.Pct, ev.Detail)
		}
	}

	<-stderrDone
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	info := parser.Result()
	if waitErr != nil && len(info.Titles) == 0 {
		if lastErrMsg != "" {
			return nil, fmt.Errorf("makemkvcon scan failed: %s (%w)", lastErrMsg, waitErr)
		}
		if len(stderrLines) > 0 {
			return nil, fmt.Errorf("makemkvcon scan failed: %s (%w)", stderrLines[len(stderrLines)-1], waitErr)
		}
		return nil, fmt.Errorf("makemkvcon scan failed: %w", waitErr)
	}

	// If minLengthSec filtered out every title, retry once with minlength=0 so short discs still work.
	if len(info.Titles) == 0 && minLengthSec > 0 {
		if onLog != nil {
			onLog(fmt.Sprintf("No titles >= %ds found; rescanning with minlength=0", minLengthSec))
		}
		return ScanDisc(ctx, bin, device, 0, onProgress, onLog)
	}

	if len(info.Titles) == 0 {
		if lastErrMsg != "" {
			return nil, fmt.Errorf("no titles found on disc (%s)", lastErrMsg)
		}
		return nil, fmt.Errorf("no titles found on disc")
	}

	return info, nil
}

// SelectMainTitle chooses the main feature movie from a list of discovered titles.
func SelectMainTitle(titles []TitleInfo, minLengthSec int) (TitleInfo, string, error) {
	if len(titles) == 0 {
		return TitleInfo{}, "", fmt.Errorf("no titles available")
	}

	candidates := make([]TitleInfo, 0, len(titles))
	for _, t := range titles {
		if t.DurationSec >= minLengthSec && t.DurationSec > 0 {
			candidates = append(candidates, t)
		}
	}
	fallbackUsed := false
	if len(candidates) == 0 {
		fallbackUsed = true
		for _, t := range titles {
			if t.DurationSec > 0 {
				candidates = append(candidates, t)
			}
		}
		if len(candidates) == 0 {
			candidates = append(candidates, titles...)
		}
	}

	// 1. Prefer MakeMKV's BD-J main feature annotation ("FPL_MainFeature") when present.
	var fpl []TitleInfo
	for _, t := range candidates {
		if strings.Contains(strings.ToLower(t.Comment), "fpl_mainfeature") {
			fpl = append(fpl, t)
		}
	}
	if len(fpl) > 0 {
		sort.SliceStable(fpl, func(i, j int) bool {
			if fpl[i].DurationSec != fpl[j].DurationSec {
				return fpl[i].DurationSec > fpl[j].DurationSec
			}
			if fpl[i].SizeBytes != fpl[j].SizeBytes {
				return fpl[i].SizeBytes > fpl[j].SizeBytes
			}
			return fpl[i].ID < fpl[j].ID
		})
		chosen := fpl[0]
		return chosen, fmt.Sprintf("MakeMKV main feature (%s, %d ch)", chosen.Duration, chosen.Chapters), nil
	}

	// 2. Find longest duration; among titles near max duration (within 3% or 120s),
	// prefer richer chapters and larger file size to avoid bare/commentary playlists.
	maxDur := 0
	for _, t := range candidates {
		if t.DurationSec > maxDur {
			maxDur = t.DurationSec
		}
	}
	tolerance := maxDur * 3 / 100
	if tolerance < 120 {
		tolerance = 120
	}

	var top []TitleInfo
	for _, t := range candidates {
		if maxDur-t.DurationSec <= tolerance {
			top = append(top, t)
		}
	}

	sort.SliceStable(top, func(i, j int) bool {
		// Meaningful chapter advantage (>= 2 chapters) wins among near-equal runtimes.
		if absInt(top[i].Chapters-top[j].Chapters) >= 2 {
			return top[i].Chapters > top[j].Chapters
		}
		if top[i].SizeBytes != top[j].SizeBytes {
			return top[i].SizeBytes > top[j].SizeBytes
		}
		if top[i].DurationSec != top[j].DurationSec {
			return top[i].DurationSec > top[j].DurationSec
		}
		return top[i].ID < top[j].ID
	})

	chosen := top[0]
	reason := fmt.Sprintf("Longest feature (%s", chosen.Duration)
	if chosen.Chapters > 0 {
		reason += fmt.Sprintf(", %d ch", chosen.Chapters)
	}
	if chosen.SizeHuman != "" {
		reason += fmt.Sprintf(", %s", chosen.SizeHuman)
	}
	reason += ")"
	if fallbackUsed && minLengthSec > 0 {
		reason += fmt.Sprintf(" [below %dm min]", minLengthSec/60)
	}
	return chosen, reason, nil
}

// RipResult describes the output MKV produced by RipTitle.
type RipResult struct {
	OutputPath string `json:"output_path"`
	SizeBytes  int64  `json:"size_bytes"`
}

// RipTitle rips a single title from device into outputDir using `makemkvcon -r mkv`.
// minLengthSec MUST match the minLength used during ScanDisc so titleID indexes identically.
func RipTitle(
	ctx context.Context,
	bin string,
	device string,
	minLengthSec int,
	title TitleInfo,
	movieName string,
	outputDir string,
	createSubdir bool,
	onProgress ProgressCallback,
	onLog func(string),
) (*RipResult, error) {
	if bin == "" {
		bin = "makemkvcon"
	}
	if minLengthSec < 0 {
		minLengthSec = 0
	}

	cleanName := SanitizeName(movieName)
	if cleanName == "" {
		cleanName = fmt.Sprintf("Movie_t%02d", title.ID)
	}

	finalDir := outputDir
	if createSubdir {
		finalDir = filepath.Join(outputDir, cleanName)
	}
	if err := os.MkdirAll(finalDir, 0o755); err != nil {
		return nil, fmt.Errorf("create output dir %s: %w", finalDir, err)
	}

	stageDir, err := os.MkdirTemp(finalDir, ".discgoat-rip-*")
	if err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	source := formatSource(device)
	args := []string{
		"-r",
		"--progress=-same",
		fmt.Sprintf("--minlength=%d", minLengthSec),
		"mkv",
		source,
		strconv.Itoa(title.ID),
		stageDir,
	}

	if onLog != nil {
		onLog(fmt.Sprintf("Running: %s %s", bin, strings.Join(args, " ")))
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("makemkvcon stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("makemkvcon stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}

	var stderrLines []string
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			txt := strings.TrimSpace(sc.Text())
			if txt != "" {
				stderrLines = append(stderrLines, txt)
			}
		}
	}()

	parser := newRobotParser(device, minLengthSec)
	startedAt := time.Now()
	var lastBytes int64
	lastSample := startedAt
	var smoothSpeed float64
	var lastErrMsg string

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		ev := parser.Feed(line)
		if ev.LogMsg != "" {
			if onLog != nil {
				onLog(ev.LogMsg)
			}
			low := strings.ToLower(ev.LogMsg)
			if strings.Contains(low, "failed") || strings.Contains(low, "error") || strings.Contains(low, "expired") {
				lastErrMsg = ev.LogMsg
			}
		}
		if ev.HasProgress && onProgress != nil {
			written := dirMKVBytes(stageDir)
			now := time.Now()
			dt := now.Sub(lastSample).Seconds()
			if dt >= 0.8 && written >= lastBytes {
				inst := float64(written-lastBytes) / dt
				if smoothSpeed <= 0 {
					smoothSpeed = inst
				} else {
					smoothSpeed = smoothSpeed*0.7 + inst*0.3
				}
				lastBytes = written
				lastSample = now
			}
			var eta int64
			if ev.Pct >= 1.0 && ev.Pct < 100.0 {
				elapsed := now.Sub(startedAt).Seconds()
				if elapsed >= 2.0 {
					eta = int64(elapsed * (100.0 - ev.Pct) / ev.Pct)
				}
			}
			onProgress(ev.Pct, ev.Detail, written, int64(smoothSpeed), eta)
		}
	}

	<-stderrDone
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if waitErr != nil {
		if lastErrMsg != "" {
			return nil, fmt.Errorf("makemkvcon rip failed: %s (%w)", lastErrMsg, waitErr)
		}
		if len(stderrLines) > 0 {
			return nil, fmt.Errorf("makemkvcon rip failed: %s (%w)", stderrLines[len(stderrLines)-1], waitErr)
		}
		return nil, fmt.Errorf("makemkvcon rip failed: %w", waitErr)
	}

	produced, err := findLargestMKV(stageDir)
	if err != nil {
		return nil, err
	}

	finalPath := uniqueFilePath(finalDir, cleanName+".mkv")
	if err := moveFile(produced, finalPath); err != nil {
		return nil, fmt.Errorf("move ripped mkv to %s: %w", finalPath, err)
	}
	_ = os.RemoveAll(stageDir)
	cleanupStage = false

	st, err := os.Stat(finalPath)
	if err != nil {
		return nil, fmt.Errorf("stat ripped file: %w", err)
	}
	return &RipResult{
		OutputPath: finalPath,
		SizeBytes:  st.Size(),
	}, nil
}

// robotEvent represents a parsed progress or log event from a single makemkvcon -r line.
type robotEvent struct {
	HasProgress bool
	Pct         float64
	Detail      string
	LogMsg      string
}

type robotParser struct {
	info     DiscInfo
	titles   map[int]*TitleInfo
	streams  map[int]map[int]*StreamInfo
	curTask  string
	curSub   string
	seenLogs map[string]struct{}
}

func newRobotParser(device string, minLength int) *robotParser {
	return &robotParser{
		info: DiscInfo{
			Device:    device,
			MinLength: minLength,
		},
		titles:   make(map[int]*TitleInfo),
		streams:  make(map[int]map[int]*StreamInfo),
		seenLogs: make(map[string]struct{}),
	}
}

func (p *robotParser) Feed(line string) robotEvent {
	colon := strings.IndexByte(line, ':')
	if colon <= 0 {
		return robotEvent{}
	}
	tag := line[:colon]
	rest := line[colon+1:]
	fields := ParseRobotFields(rest)

	switch tag {
	case "CINFO":
		// CINFO:attrId,code,value
		if len(fields) >= 3 {
			attrID, _ := strconv.Atoi(fields[0])
			val := strings.TrimSpace(fields[2])
			switch attrID {
			case 1:
				p.info.DiscType = val
			case 2:
				p.info.DiscName = val
			case 32:
				p.info.VolumeName = val
			}
		}

	case "TINFO":
		// TINFO:titleId,attrId,code,value
		if len(fields) >= 4 {
			titleID, err1 := strconv.Atoi(fields[0])
			attrID, err2 := strconv.Atoi(fields[1])
			if err1 == nil && err2 == nil {
				t := p.getTitle(titleID)
				val := strings.TrimSpace(fields[3])
				switch attrID {
				case 2:
					t.Name = val
				case 8:
					t.Chapters, _ = strconv.Atoi(val)
				case 9:
					t.Duration = val
					t.DurationSec = ParseDurationSec(val)
				case 10:
					t.SizeHuman = val
				case 11:
					t.SizeBytes, _ = strconv.ParseInt(val, 10, 64)
				case 16:
					t.SourceFile = val
				case 25:
					t.SegmentsCount, _ = strconv.Atoi(val)
				case 26:
					t.SegmentsMap = val
				case 27:
					t.OutputFile = val
				case 49:
					t.Comment = val
				}
			}
		}

	case "SINFO":
		// SINFO:titleId,streamId,attrId,code,value
		if len(fields) >= 5 {
			titleID, err1 := strconv.Atoi(fields[0])
			streamID, err2 := strconv.Atoi(fields[1])
			attrID, err3 := strconv.Atoi(fields[2])
			if err1 == nil && err2 == nil && err3 == nil {
				st := p.getStream(titleID, streamID)
				val := strings.TrimSpace(fields[4])
				switch attrID {
				case 1:
					st.Type = val
				case 3:
					st.Language = val
				case 6:
					st.Codec = val
				case 19:
					st.Resolution = val
				}
			}
		}

	case "PRGT":
		// PRGT:code,id,name
		if len(fields) >= 3 {
			p.curTask = strings.TrimSpace(fields[2])
		}

	case "PRGC":
		// PRGC:code,id,name
		if len(fields) >= 3 {
			p.curSub = strings.TrimSpace(fields[2])
		}

	case "PRGV":
		// PRGV:current,total,max
		if len(fields) >= 3 {
			cur, _ := strconv.ParseFloat(fields[0], 64)
			tot, _ := strconv.ParseFloat(fields[1], 64)
			maxV, _ := strconv.ParseFloat(fields[2], 64)
			if maxV <= 0 {
				maxV = 65536
			}
			raw := tot
			if raw <= 0 {
				raw = cur
			}
			pct := (raw / maxV) * 100.0
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			detail := p.curSub
			if detail == "" {
				detail = p.curTask
			}
			return robotEvent{
				HasProgress: true,
				Pct:         pct,
				Detail:      detail,
			}
		}

	case "MSG":
		// MSG:code,flags,count,message,format,params...
		if len(fields) >= 4 {
			msg := strings.TrimSpace(fields[3])
			if msg != "" {
				// Avoid flooding logs with identical lines.
				if _, dup := p.seenLogs[msg]; !dup {
					p.seenLogs[msg] = struct{}{}
					return robotEvent{LogMsg: msg}
				}
			}
		}
	}

	return robotEvent{}
}

func (p *robotParser) getTitle(id int) *TitleInfo {
	t, ok := p.titles[id]
	if !ok {
		t = &TitleInfo{ID: id}
		p.titles[id] = t
	}
	return t
}

func (p *robotParser) getStream(titleID, streamID int) *StreamInfo {
	m, ok := p.streams[titleID]
	if !ok {
		m = make(map[int]*StreamInfo)
		p.streams[titleID] = m
	}
	st, ok := m[streamID]
	if !ok {
		st = &StreamInfo{ID: streamID}
		m[streamID] = st
	}
	return st
}

func (p *robotParser) Result() *DiscInfo {
	ids := make([]int, 0, len(p.titles))
	for id := range p.titles {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	p.info.Titles = make([]TitleInfo, 0, len(ids))
	for _, id := range ids {
		t := *p.titles[id]
		if t.Name == "" {
			t.Name = p.info.DiscName
		}
		if sm, ok := p.streams[id]; ok && len(sm) > 0 {
			sids := make([]int, 0, len(sm))
			for sid := range sm {
				sids = append(sids, sid)
			}
			sort.Ints(sids)
			t.Streams = make([]StreamInfo, 0, len(sids))
			for _, sid := range sids {
				t.Streams = append(t.Streams, *sm[sid])
			}
			t.TrackSummary = formatTrackSummary(t.Streams)
		}
		p.info.Titles = append(p.info.Titles, t)
	}
	out := p.info
	return &out
}

func formatTrackSummary(streams []StreamInfo) string {
	var videoPart string
	var audioLangs []string
	var subLangs []string
	seenAudio := map[string]struct{}{}
	seenSub := map[string]struct{}{}

	for _, s := range streams {
		typ := strings.ToLower(s.Type)
		switch {
		case strings.Contains(typ, "video"):
			if videoPart == "" {
				parts := []string{}
				if s.Resolution != "" {
					parts = append(parts, s.Resolution)
				}
				if s.Codec != "" {
					parts = append(parts, s.Codec)
				}
				videoPart = strings.Join(parts, " ")
			}
		case strings.Contains(typ, "audio"):
			lbl := s.Language
			if lbl == "" {
				lbl = "und"
			}
			if s.Codec != "" {
				lbl = lbl + " (" + s.Codec + ")"
			}
			if _, dup := seenAudio[lbl]; !dup {
				seenAudio[lbl] = struct{}{}
				audioLangs = append(audioLangs, lbl)
			}
		case strings.Contains(typ, "sub"):
			lbl := s.Language
			if lbl == "" {
				lbl = "und"
			}
			if _, dup := seenSub[lbl]; !dup {
				seenSub[lbl] = struct{}{}
				subLangs = append(subLangs, lbl)
			}
		}
	}

	var parts []string
	if videoPart != "" {
		parts = append(parts, videoPart)
	}
	if len(audioLangs) > 0 {
		if len(audioLangs) > 3 {
			audioLangs = append(audioLangs[:3], fmt.Sprintf("+%d", len(audioLangs)-3))
		}
		parts = append(parts, "Audio: "+strings.Join(audioLangs, ", "))
	}
	if len(subLangs) > 0 {
		if len(subLangs) > 4 {
			subLangs = append(subLangs[:4], fmt.Sprintf("+%d", len(subLangs)-4))
		}
		parts = append(parts, "Subs: "+strings.Join(subLangs, ", "))
	}
	return strings.Join(parts, " · ")
}

// ParseRobotFields splits a MakeMKV robot-mode CSV payload, handling quoted strings and escaped quotes.
func ParseRobotFields(s string) []string {
	var fields []string
	var cur strings.Builder
	inQuote := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote {
			if ch == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if ch == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					cur.WriteByte('"')
					i++
					continue
				}
				inQuote = false
				continue
			}
			cur.WriteByte(ch)
		} else {
			if ch == '"' && cur.Len() == 0 {
				inQuote = true
				continue
			}
			if ch == ',' {
				fields = append(fields, cur.String())
				cur.Reset()
				continue
			}
			cur.WriteByte(ch)
		}
	}
	fields = append(fields, cur.String())
	return fields
}

// ParseDurationSec parses "H:MM:SS" or "MM:SS" into total seconds.
func ParseDurationSec(s string) int {
	parts := strings.Split(strings.TrimSpace(s), ":")
	switch len(parts) {
	case 3:
		h, _ := strconv.Atoi(parts[0])
		m, _ := strconv.Atoi(parts[1])
		sec, _ := strconv.Atoi(parts[2])
		return h*3600 + m*60 + sec
	case 2:
		m, _ := strconv.Atoi(parts[0])
		sec, _ := strconv.Atoi(parts[1])
		return m*60 + sec
	case 1:
		sec, _ := strconv.Atoi(parts[0])
		return sec
	default:
		return 0
	}
}

func formatSource(device string) string {
	device = strings.TrimSpace(device)
	if strings.HasPrefix(device, "dev:") || strings.HasPrefix(device, "disc:") || strings.HasPrefix(device, "iso:") || strings.HasPrefix(device, "file:") {
		return device
	}
	return "dev:" + device
}

var unsafeFilenameRe = regexp.MustCompile(`[^a-zA-Z0-9._\- ]+`)
var multiSpaceRe = regexp.MustCompile(`\s+`)

// SanitizeName converts a disc/movie title into a clean, filesystem-safe filename stem.
func SanitizeName(name string) string {
	s := strings.TrimSpace(name)
	s = strings.ReplaceAll(s, "_", " ")
	s = unsafeFilenameRe.ReplaceAllString(s, "")
	s = multiSpaceRe.ReplaceAllString(s, " ")
	s = strings.Trim(s, " .-_")
	if len(s) > 120 {
		s = strings.TrimSpace(s[:120])
	}
	return s
}

func dirMKVBytes(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".mkv") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			total += fi.Size()
		}
	}
	return total
}

func findLargestMKV(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("read rip dir: %w", err)
	}
	var bestPath string
	var bestSize int64 = -1
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".mkv") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if fi.Size() > bestSize {
			bestSize = fi.Size()
			bestPath = filepath.Join(dir, e.Name())
		}
	}
	if bestPath == "" {
		return "", fmt.Errorf("makemkvcon finished without producing an .mkv file")
	}
	return bestPath, nil
}

func uniqueFilePath(dir, filename string) string {
	candidate := filepath.Join(dir, filename)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	for i := 2; i < 1000; i++ {
		c := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(c); os.IsNotExist(err) {
			return c
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s_%d%s", stem, time.Now().Unix(), ext))
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
