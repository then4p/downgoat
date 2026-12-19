package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
	"downgoat/internal/drive"
	"downgoat/internal/extract"
	"downgoat/internal/jellyfin"
	"downgoat/internal/makemkv"
	"downgoat/internal/media"
	"downgoat/internal/ratelimit"
)

const maxJobLogs = 400

// DiscRunner abstracts optical drive / MakeMKV / Jellyfin lookup calls for clean testing.
type DiscRunner interface {
	ProbeDrive(ctx context.Context, configuredDevice string) drive.Status
	EjectDrive(ctx context.Context, ejectBin, device string) error
	CheckDiscCapabilities(ctx context.Context, cfg config.Config) (mkOK bool, mkDetail string, ejOK bool)
	ScanDisc(ctx context.Context, bin, device string, minLengthSec int, onProgress func(float64, string), onLog func(string)) (*makemkv.DiscInfo, error)
	RipTitle(ctx context.Context, bin, device string, minLengthSec int, title makemkv.TitleInfo, movieName, outputDir string, createSubdir bool, onProgress makemkv.ProgressCallback, onLog func(string)) (*makemkv.RipResult, error)
	IdentifyTitle(ctx context.Context, omdbKey, name string, runtimeSec int) (jellyfin.Result, error)
}

type defaultDiscRunner struct{}

func (defaultDiscRunner) ProbeDrive(ctx context.Context, configuredDevice string) drive.Status {
	return drive.Probe(ctx, configuredDevice)
}

func (defaultDiscRunner) EjectDrive(ctx context.Context, ejectBin, device string) error {
	return drive.Eject(ctx, ejectBin, device)
}

func (defaultDiscRunner) CheckDiscCapabilities(ctx context.Context, cfg config.Config) (bool, string, bool) {
	mkOK, mkDetail := makemkv.CheckCapability(ctx, cfg.MakeMKVBin)
	_, ejErr := exec.LookPath(cfg.EjectBin)
	return mkOK, mkDetail, ejErr == nil
}

func (defaultDiscRunner) ScanDisc(ctx context.Context, bin, device string, minLengthSec int, onProgress func(float64, string), onLog func(string)) (*makemkv.DiscInfo, error) {
	return makemkv.ScanDisc(ctx, bin, device, minLengthSec, onProgress, onLog)
}

func (defaultDiscRunner) RipTitle(ctx context.Context, bin, device string, minLengthSec int, title makemkv.TitleInfo, movieName, outputDir string, createSubdir bool, onProgress makemkv.ProgressCallback, onLog func(string)) (*makemkv.RipResult, error) {
	return makemkv.RipTitle(ctx, bin, device, minLengthSec, title, movieName, outputDir, createSubdir, onProgress, onLog)
}

// Manager orchestrates HTTP downloads, optical disc ripping, rate limiting, extraction,
// in-process QSV/VMAF re-encoding, and Jellyfin library copies.
type Manager struct {
	cfgStore   *config.Store
	limiter    *ratelimit.Limiter
	discRunner DiscRunner
	client     *http.Client

	mu             sync.RWMutex
	caps           Capabilities
	driveStatus    drive.Status
	handled        *handledDisc
	watchPaused    bool
	queuePaused    bool
	activeDL       int
	activeRip      bool
	activePostProc int
	activeCopy     bool
	jobs           []*Job
	jobMap         map[string]*Job
	cancels        map[string]context.CancelFunc
	statePath      string

	wakeCh      chan struct{}
	wakeWatchCh chan struct{}
	subMu       sync.Mutex
	subs        map[chan struct{}]struct{}
	rootCtx     context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

// NewManager initializes the unified queue manager with default OS/CLI runners.
func NewManager(cfgStore *config.Store) (*Manager, error) {
	return NewManagerWithDiscRunner(cfgStore, defaultDiscRunner{})
}

// NewManagerWithDiscRunner initializes the manager with a custom DiscRunner (useful for testing).
func NewManagerWithDiscRunner(cfgStore *config.Store, discRunner DiscRunner) (*Manager, error) {
	if discRunner == nil {
		discRunner = defaultDiscRunner{}
	}
	cfg := cfgStore.Get()
	_ = makemkv.SyncKey(cfg.MakeMKVKey)

	probeCtx, cancelProbe := context.WithTimeout(context.Background(), 10*time.Second)
	mediaCaps := media.CheckCapabilities(probeCtx, cfg.FFmpegBin, cfg.FFprobeBin)
	mkOK, mkDetail, ejOK := discRunner.CheckDiscCapabilities(probeCtx, cfg)
	initialDrive := discRunner.ProbeDrive(probeCtx, cfg.Device)
	cancelProbe()

	caps := Capabilities{
		Capabilities:     mediaCaps,
		MakeMKVAvailable: mkOK,
		MakeMKVDetail:    mkDetail,
		EjectAvailable:   ejOK,
	}

	rootCtx, cancel := context.WithCancel(context.Background())

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   20 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
	}

	m := &Manager{
		cfgStore:    cfgStore,
		limiter:     ratelimit.New(cfg.RateLimitBytesPerSec),
		discRunner:  discRunner,
		client:      &http.Client{Transport: transport},
		caps:        caps,
		driveStatus: initialDrive,
		jobMap:      make(map[string]*Job),
		cancels:     make(map[string]context.CancelFunc),
		statePath:   filepath.Join(cfg.StateDir, "jobs.json"),
		wakeCh:      make(chan struct{}, 1),
		wakeWatchCh: make(chan struct{}, 1),
		subs:        make(map[chan struct{}]struct{}),
		rootCtx:     rootCtx,
		cancel:      cancel,
	}

	m.loadState()
	m.restoreHandledLocked(initialDrive)

	m.wg.Add(3)
	go m.driveWatchLoop()
	go m.schedulerLoop()
	go m.tickerBroadcastLoop()

	m.wakeWatcher()
	m.wakeScheduler()

	return m, nil
}

// Close gracefully stops background loops, active jobs, and persists state.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
	m.mu.Lock()
	_ = m.saveStateLocked()
	m.mu.Unlock()
}

// Capabilities returns detected ffmpeg/QSV/VMAF and MakeMKV/eject capabilities.
func (m *Manager) Capabilities() Capabilities {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.caps
}

// RefreshCapabilities re-probes hardware/ffmpeg and disc tool capabilities.
func (m *Manager) RefreshCapabilities(ctx context.Context) Capabilities {
	cfg := m.cfgStore.Get()
	mediaCaps := media.CheckCapabilities(ctx, cfg.FFmpegBin, cfg.FFprobeBin)
	mkOK, mkDetail, ejOK := m.discRunner.CheckDiscCapabilities(ctx, cfg)
	caps := Capabilities{
		Capabilities:     mediaCaps,
		MakeMKVAvailable: mkOK,
		MakeMKVDetail:    mkDetail,
		EjectAvailable:   ejOK,
	}
	m.mu.Lock()
	m.caps = caps
	m.mu.Unlock()
	m.notifySubscribers()
	return caps
}

// UpdateConfig updates runtime settings, live rate limit, MakeMKV key, and wakes loops.
func (m *Manager) UpdateConfig(fn func(*config.Config)) (config.Config, error) {
	updated, err := m.cfgStore.Update(fn)
	if err != nil {
		return updated, err
	}
	m.limiter.SetLimit(updated.RateLimitBytesPerSec)
	_ = makemkv.SyncKey(updated.MakeMKVKey)
	m.wakeWatcher()
	m.wakeScheduler()
	m.notifySubscribers()
	return updated, nil
}

// SetRateLimit updates the global download speed limit in bytes/sec (0 = unlimited).
func (m *Manager) SetRateLimit(bytesPerSec int64) (config.Config, error) {
	return m.UpdateConfig(func(c *config.Config) {
		c.RateLimitBytesPerSec = bytesPerSec
	})
}

// SetQueuePaused pauses or resumes starting new queued download jobs (and pauses active downloads if paused).
func (m *Manager) SetQueuePaused(paused bool) {
	m.mu.Lock()
	m.queuePaused = paused
	if paused {
		for id, j := range m.jobMap {
			if !j.IsDisc() && j.State == StateDownloading {
				j.State = StatePaused
				j.SpeedBytesPerS = 0
				j.ETASeconds = 0
				j.StageDetail = "Queue paused"
				j.UpdatedAt = time.Now()
				if cf, ok := m.cancels[id]; ok {
					cf()
				}
			}
		}
	} else {
		for _, j := range m.jobs {
			if !j.IsDisc() && j.State == StatePaused {
				j.State = StateQueued
				j.StageDetail = "Queued"
				j.UpdatedAt = time.Now()
			}
		}
	}
	_ = m.saveStateLocked()
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
}

// SetWatchPaused pauses or resumes automatic ripping when discs are inserted.
func (m *Manager) SetWatchPaused(paused bool) {
	m.mu.Lock()
	m.watchPaused = paused
	m.mu.Unlock()
	if !paused {
		m.wakeWatcher()
	}
	m.notifySubscribers()
}

// AddURLs validates and enqueues one or more HTTP(S) URLs.
func (m *Manager) AddURLs(req AddRequest) ([]*Job, error) {
	subdir, err := sanitizeSubdir(req.Subdir)
	if err != nil {
		return nil, err
	}

	cfg := m.cfgStore.Get()
	autoExtract := cfg.AutoExtract
	if req.AutoExtract != nil {
		autoExtract = *req.AutoExtract
	}
	autoReencode := cfg.AutoReencode
	if req.AutoReencode != nil {
		autoReencode = *req.AutoReencode
	}
	reencodeAudio := cfg.ReencodeAudio
	if req.ReencodeAudio != nil {
		reencodeAudio = *req.ReencodeAudio
	}
	keepOriginal := cfg.KeepOriginal
	if req.KeepOriginal != nil {
		keepOriginal = *req.KeepOriginal
	}
	outputSuffix := cfg.OutputSuffix
	if req.OutputSuffix != nil {
		outputSuffix = sanitizeSuffix(*req.OutputSuffix)
	}
	if outputSuffix == "" {
		outputSuffix = "_encoded"
	}
	if !autoReencode {
		reencodeAudio = false
		keepOriginal = false
	}

	var added []*Job
	now := time.Now()

	m.mu.Lock()
	for _, raw := range req.URLs {
		uStr := strings.TrimSpace(raw)
		if uStr == "" {
			continue
		}
		parsed, err := url.Parse(uStr)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			m.mu.Unlock()
			return nil, fmt.Errorf("invalid http(s) url: %q", uStr)
		}

		fname := filenameFromURL(parsed)
		job := &Job{
			ID:            newID(),
			Type:          JobTypeDownload,
			URL:           uStr,
			Subdir:        subdir,
			Filename:      fname,
			State:         StateQueued,
			StageDetail:   "Queued",
			AutoExtract:   autoExtract,
			AutoReencode:  autoReencode,
			ReencodeAudio: reencodeAudio,
			KeepOriginal:  keepOriginal,
			OutputSuffix:  outputSuffix,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		modeLabel := "replace"
		if keepOriginal {
			modeLabel = "keep+" + outputSuffix
		}
		appendJobLog(job, fmt.Sprintf("Added to queue: %s (extract=%v, reencode=%v, audio=%s, output=%s)",
			uStr, autoExtract, autoReencode, map[bool]string{true: "opus", false: "copy"}[reencodeAudio], modeLabel))
		m.jobs = append(m.jobs, job)
		m.jobMap[job.ID] = job
		added = append(added, cloneJob(job))
	}
	if len(added) == 0 {
		m.mu.Unlock()
		return nil, fmt.Errorf("no valid URLs provided")
	}
	m.normalizeJobOrderLocked()
	_ = m.saveStateLocked()
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return added, nil
}

// TriggerRip manually enqueues a disc rip job for the currently inserted disc.
func (m *Manager) TriggerRip(req RipRequest) (*Job, error) {
	cfg := m.cfgStore.Get()

	probeCtx, cancel := context.WithTimeout(m.rootCtx, 4*time.Second)
	st := m.discRunner.ProbeDrive(probeCtx, cfg.Device)
	cancel()

	m.mu.Lock()
	m.driveStatus = st
	if !st.Connected {
		m.mu.Unlock()
		return nil, fmt.Errorf("no optical drive connected (%s)", cfg.Device)
	}
	if st.State != drive.StateDiscReady {
		detail := st.Detail
		if detail == "" {
			detail = string(st.State)
		}
		m.mu.Unlock()
		return nil, fmt.Errorf("disc not ready: %s", detail)
	}
	if m.hasActiveOrQueuedRipLocked() {
		m.mu.Unlock()
		return nil, fmt.Errorf("a disc rip is already queued or in progress")
	}

	job := m.newDiscJobLocked(cfg, st, req, "manual")
	m.handled = discOf(st)
	m.jobs = append([]*Job{job}, m.jobs...)
	m.jobMap[job.ID] = job
	m.normalizeJobOrderLocked()
	_ = m.saveStateLocked()
	cp := cloneJob(job)
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return cp, nil
}

// EjectDrive opens the optical drive tray if no rip is currently active.
func (m *Manager) EjectDrive() error {
	cfg := m.cfgStore.Get()

	m.mu.RLock()
	if m.activeRip {
		m.mu.RUnlock()
		return fmt.Errorf("cannot eject while ripping is in progress")
	}
	dev := m.driveStatus.Device
	if dev == "" || dev == "auto" {
		dev = cfg.Device
	}
	m.mu.RUnlock()

	ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
	defer cancel()
	if err := m.discRunner.EjectDrive(ctx, cfg.EjectBin, dev); err != nil {
		return err
	}

	m.markEjected()
	m.notifySubscribers()
	return nil
}

// ReorderJobs reorders queued/paused jobs behind currently running jobs.
func (m *Manager) ReorderJobs(orderedIDs []string) error {
	m.mu.Lock()
	var running, queueable, finished []*Job
	qMap := make(map[string]*Job)
	for _, j := range m.jobs {
		switch {
		case isRunningState(j.State):
			running = append(running, j)
		case isQueueableState(j.State):
			qMap[j.ID] = j
			queueable = append(queueable, j)
		default:
			finished = append(finished, j)
		}
	}

	seen := make(map[string]bool, len(orderedIDs))
	reordered := make([]*Job, 0, len(queueable))
	for _, id := range orderedIDs {
		if j, ok := qMap[id]; ok && !seen[id] {
			reordered = append(reordered, j)
			seen[id] = true
		}
	}
	for _, j := range queueable {
		if !seen[j.ID] {
			reordered = append(reordered, j)
		}
	}

	next := make([]*Job, 0, len(m.jobs))
	next = append(next, running...)
	next = append(next, reordered...)
	next = append(next, finished...)
	m.jobs = next
	_ = m.saveStateLocked()
	m.mu.Unlock()

	m.notifySubscribers()
	return nil
}

func (m *Manager) normalizeJobOrderLocked() {
	var running, queueable, finished []*Job
	for _, j := range m.jobs {
		switch {
		case isRunningState(j.State):
			running = append(running, j)
		case isQueueableState(j.State):
			queueable = append(queueable, j)
		default:
			finished = append(finished, j)
		}
	}
	next := make([]*Job, 0, len(m.jobs))
	next = append(next, running...)
	next = append(next, queueable...)
	next = append(next, finished...)
	m.jobs = next
}

func isRunningState(s JobState) bool {
	switch s {
	case StateDownloading, StateScanning, StateAwaitingSelection, StateRipping,
		StateExtracting, StateAnalyzing, StateEncoding, StateVerifying:
		return true
	default:
		return false
	}
}

func isQueueableState(s JobState) bool {
	return s == StateQueued || s == StatePaused || s == StateEncodeQueued
}

// UpdateJobOptions updates per-job post-processing flags before the relevant stage begins.
func (m *Manager) UpdateJobOptions(id string, upd JobOptionsUpdate) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	j, ok := m.jobMap[id]
	if !ok {
		return nil, fmt.Errorf("job not found")
	}

	if j.IsDisc() {
		canEditPick := j.State == StateQueued || j.State == StateScanning
		canEditEject := j.State == StateQueued || j.State == StateScanning || j.State == StateAwaitingSelection || j.State == StateRipping
		canEditEncode := canEditEject || j.State == StateEncodeQueued || j.State == StateFailed

		if upd.PickTitle != nil {
			if !canEditPick {
				return nil, fmt.Errorf("cannot change pick_title after scan finishes")
			}
			j.PickTitle = *upd.PickTitle
		}
		if upd.AutoEject != nil {
			if !canEditEject {
				return nil, fmt.Errorf("cannot change auto_eject after ripping finishes")
			}
			j.AutoEject = *upd.AutoEject
		}
		if upd.AutoReencode != nil || upd.ReencodeAudio != nil || upd.KeepOriginal != nil || upd.OutputSuffix != nil {
			if !canEditEncode {
				return nil, fmt.Errorf("cannot change re-encode options while job is %s", j.State)
			}
			if upd.AutoReencode != nil {
				j.AutoReencode = *upd.AutoReencode
			}
			if upd.ReencodeAudio != nil {
				j.ReencodeAudio = *upd.ReencodeAudio
			}
			if upd.KeepOriginal != nil {
				j.KeepOriginal = *upd.KeepOriginal
			}
			if upd.OutputSuffix != nil {
				if s := sanitizeSuffix(*upd.OutputSuffix); s != "" {
					j.OutputSuffix = s
				}
			}
		}
	} else {
		switch j.State {
		case StateQueued, StateDownloading, StatePaused, StateFailed:
		default:
			return nil, fmt.Errorf("cannot change options while job is %s", j.State)
		}
		if upd.AutoExtract != nil {
			j.AutoExtract = *upd.AutoExtract
		}
		if upd.AutoReencode != nil {
			j.AutoReencode = *upd.AutoReencode
			if !j.AutoReencode {
				j.ReencodeAudio = false
				j.KeepOriginal = false
			}
		}
		if upd.ReencodeAudio != nil && j.AutoReencode {
			j.ReencodeAudio = *upd.ReencodeAudio
		}
		if upd.KeepOriginal != nil && j.AutoReencode {
			j.KeepOriginal = *upd.KeepOriginal
		}
		if upd.OutputSuffix != nil {
			if s := sanitizeSuffix(*upd.OutputSuffix); s != "" {
				j.OutputSuffix = s
			}
		}
	}

	if j.OutputSuffix == "" {
		j.OutputSuffix = "_encoded"
	}
	j.UpdatedAt = time.Now()
	_ = m.saveStateLocked()
	cp := cloneJob(j)
	m.notifySubscribers()
	return cp, nil
}

// SelectTitle picks a scanned title for a disc job in awaiting_selection and continues ripping.
func (m *Manager) SelectTitle(id string, req SelectTitleRequest) (*Job, error) {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("job %s not found", id)
	}
	if j.State != StateAwaitingSelection {
		m.mu.Unlock()
		return nil, fmt.Errorf("job is not awaiting title selection (state=%s)", j.State)
	}

	var chosen *makemkv.TitleInfo
	for i := range j.Titles {
		if j.Titles[i].ID == req.TitleID {
			j.Titles[i].Selected = true
			t := j.Titles[i]
			chosen = &t
		} else {
			j.Titles[i].Selected = false
		}
	}
	if chosen == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("title #%d not found in scanned titles", req.TitleID)
	}

	tid := req.TitleID
	j.RequestedTitle = &tid
	j.SelectedTitle = chosen
	j.SelectionReason = fmt.Sprintf("Selected title #%d (%s)", chosen.ID, chosen.Duration)
	if name := strings.TrimSpace(req.MovieName); name != "" {
		j.MovieName = name
		j.CustomName = name
		j.Filename = name
	}
	j.TotalBytes = chosen.SizeBytes
	j.State = StateQueued
	j.Progress = 0
	j.StageDetail = fmt.Sprintf("Queued to rip title #%d (%s)", chosen.ID, chosen.Duration)
	j.UpdatedAt = time.Now()
	appendJobLog(j, fmt.Sprintf("User selected title #%d (%s, %s) — continuing rip", chosen.ID, chosen.Duration, j.MovieName))
	m.normalizeJobOrderLocked()
	_ = m.saveStateLocked()
	cp := cloneJob(j)
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return cp, nil
}

// ReencodeJob queues a completed or failed job that already has a video file for in-process re-encoding.
func (m *Manager) ReencodeJob(id string) (*Job, error) {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("job %s not found", id)
	}
	if j.State != StateCompleted && j.State != StateFailed {
		m.mu.Unlock()
		return nil, fmt.Errorf("job is currently %s", j.State)
	}
	if j.Jellyfin != nil && j.Jellyfin.Status == JellyfinCopying {
		m.mu.Unlock()
		return nil, fmt.Errorf("wait for the Jellyfin copy to finish")
	}
	target := j.RippedPath
	if target == "" {
		target = j.OutputPath
	}
	if target == "" {
		target = j.FilePath
	}
	if target == "" {
		m.mu.Unlock()
		return nil, fmt.Errorf("job has no file to re-encode")
	}
	if _, err := os.Stat(target); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("file not found: %s", target)
	}

	j.AutoReencode = true
	j.State = StateEncodeQueued
	j.StageDetail = "Queued for re-encode"
	j.Progress = 0
	j.Error = ""
	j.MediaReports = nil
	j.CompletedAt = nil
	j.UpdatedAt = time.Now()
	appendJobLog(j, "Manually queued for QSV/VMAF re-encoding")
	m.normalizeJobOrderLocked()
	_ = m.saveStateLocked()
	cp := cloneJob(j)
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return cp, nil
}

// PauseJob pauses a queued or active download job.
func (m *Manager) PauseJob(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	j, ok := m.jobMap[id]
	if !ok {
		return fmt.Errorf("job not found")
	}
	if j.IsDisc() {
		return fmt.Errorf("disc rip jobs cannot be paused; use cancel")
	}
	if j.State != StateQueued && j.State != StateDownloading {
		return fmt.Errorf("job cannot be paused in state %s", j.State)
	}
	j.State = StatePaused
	j.SpeedBytesPerS = 0
	j.ETASeconds = 0
	j.StageDetail = "Paused"
	j.UpdatedAt = time.Now()
	appendJobLog(j, "Paused by user")
	if cf, ok := m.cancels[id]; ok {
		cf()
	}
	_ = m.saveStateLocked()
	m.notifySubscribers()
	return nil
}

// ResumeJob resumes a paused or failed download job, or retries a failed disc job.
func (m *Manager) ResumeJob(id string) error {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("job not found")
	}
	if j.IsDisc() {
		m.mu.Unlock()
		_, err := m.RetryJob(id)
		return err
	}
	if j.State != StatePaused && j.State != StateFailed {
		m.mu.Unlock()
		return fmt.Errorf("job cannot be resumed in state %s", j.State)
	}
	j.State = StateQueued
	j.Error = ""
	j.StageDetail = "Queued"
	j.UpdatedAt = time.Now()
	appendJobLog(j, "Re-queued by user")
	m.normalizeJobOrderLocked()
	_ = m.saveStateLocked()
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return nil
}

// RetryJob retries a failed job (from encode_queued if the rip succeeded, or re-queueing download/rip).
func (m *Manager) RetryJob(id string) (*Job, error) {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("job %s not found", id)
	}
	if !j.IsDisc() {
		if j.State != StatePaused && j.State != StateFailed {
			m.mu.Unlock()
			return nil, fmt.Errorf("only failed or paused jobs can be retried")
		}
		j.State = StateQueued
		j.Error = ""
		j.StageDetail = "Queued"
		j.UpdatedAt = time.Now()
		appendJobLog(j, "Retrying job")
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
		cp := cloneJob(j)
		m.mu.Unlock()
		m.wakeScheduler()
		m.notifySubscribers()
		return cp, nil
	}

	if j.State != StateFailed {
		m.mu.Unlock()
		return nil, fmt.Errorf("only failed jobs can be retried")
	}
	if j.Jellyfin != nil && j.Jellyfin.Status == JellyfinCopying {
		m.mu.Unlock()
		return nil, fmt.Errorf("wait for the Jellyfin copy to finish")
	}
	if j.RippedPath != "" {
		if _, err := os.Stat(j.RippedPath); err == nil && j.AutoReencode {
			j.State = StateEncodeQueued
			j.StageDetail = "Queued for re-encode retry"
			j.Progress = 0
			j.Error = ""
			j.UpdatedAt = time.Now()
			appendJobLog(j, "Retrying QSV/VMAF re-encode")
			m.normalizeJobOrderLocked()
			_ = m.saveStateLocked()
			cp := cloneJob(j)
			m.mu.Unlock()
			m.wakeScheduler()
			m.notifySubscribers()
			return cp, nil
		}
	}

	if m.hasActiveOrQueuedRipLocked() {
		m.mu.Unlock()
		return nil, fmt.Errorf("another disc rip is already queued or in progress")
	}
	j.State = StateQueued
	j.Scanned = false
	j.StageDetail = "Queued for retry"
	j.Progress = 0
	j.DownloadedBytes = 0
	j.WrittenBytes = 0
	j.SpeedBytesPerS = 0
	j.ETASeconds = 0
	j.Error = ""
	j.CompletedAt = nil
	j.UpdatedAt = time.Now()
	appendJobLog(j, "Retrying disc rip")
	m.normalizeJobOrderLocked()
	_ = m.saveStateLocked()
	cp := cloneJob(j)
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return cp, nil
}

// CancelJob cancels an active or queued job.
func (m *Manager) CancelJob(id string) error {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("job %s not found", id)
	}
	if cf, ok := m.cancels[id]; ok {
		cf()
	}
	if j.Jellyfin != nil && j.Jellyfin.Status == JellyfinCopying {
		if cf, ok := m.cancels[jellyfinKey(id)]; ok {
			cf()
		}
	}
	if j.State == StateQueued || j.State == StateAwaitingSelection || j.State == StateEncodeQueued || j.State == StatePaused {
		j.State = StateFailed
		j.Error = "Canceled by user"
		j.StageDetail = "Canceled"
		j.UpdatedAt = time.Now()
		appendJobLog(j, "Canceled by user")
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
	}
	m.mu.Unlock()
	m.notifySubscribers()
	return nil
}

// DeleteJob cancels if active, removes the job from history, and optionally removes output files.
func (m *Manager) DeleteJob(id string, deleteFiles bool) error {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("job not found")
	}
	if cf, ok := m.cancels[id]; ok {
		cf()
		delete(m.cancels, id)
	}
	if cf, ok := m.cancels[jellyfinKey(id)]; ok {
		cf()
	}
	filePath := j.FilePath
	rippedPath := j.RippedPath
	outputPath := j.OutputPath

	delete(m.jobMap, id)
	filtered := make([]*Job, 0, len(m.jobs))
	for _, item := range m.jobs {
		if item.ID != id {
			filtered = append(filtered, item)
		}
	}
	m.jobs = filtered
	_ = m.saveStateLocked()
	m.mu.Unlock()

	if deleteFiles {
		seen := map[string]bool{}
		for _, p := range []string{filePath, rippedPath, outputPath} {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			_ = os.Remove(p + ".part")
			_ = os.Remove(p)
		}
	}

	m.wakeScheduler()
	m.notifySubscribers()
	return nil
}

// ClearCompleted removes all completed jobs except those whose Jellyfin copy is still open.
func (m *Manager) ClearCompleted() int {
	m.mu.Lock()
	removed := 0
	kept := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		if j.State == StateCompleted && (j.Jellyfin == nil || j.Jellyfin.Status == JellyfinDone) {
			delete(m.jobMap, j.ID)
			removed++
		} else {
			kept = append(kept, j)
		}
	}
	m.jobs = kept
	_ = m.saveStateLocked()
	m.mu.Unlock()
	if removed > 0 {
		m.notifySubscribers()
	}
	return removed
}

// GetJob returns a snapshot copy of a single job.
func (m *Manager) GetJob(id string) (*Job, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	j, ok := m.jobMap[id]
	if !ok {
		return nil, false
	}
	return cloneJob(j), true
}

// Snapshot returns the full live state for API / Web UI.
func (m *Manager) Snapshot() Snapshot {
	cfg := m.cfgStore.Get()
	usage, _ := disk.GetUsage(cfg.DownloadDir)
	ripUsage := usage
	if cfg.EffectiveRipDir() != cfg.DownloadDir {
		ripUsage, _ = disk.GetUsage(cfg.EffectiveRipDir())
	}

	m.mu.RLock()
	jobs := make([]*Job, 0, len(m.jobs))
	var totalSpeed int64
	for _, j := range m.jobs {
		jobs = append(jobs, cloneJob(j))
		if j.State == StateDownloading || j.State == StateRipping {
			totalSpeed += j.SpeedBytesPerS
		}
	}
	snap := Snapshot{
		QueuePaused:     m.queuePaused,
		WatchPaused:     m.watchPaused,
		TotalSpeedBytes: totalSpeed,
		RateLimitBytes:  m.limiter.Limit(),
		ActiveDownloads: m.activeDL,
		ActiveRip:       m.activeRip,
		ActivePostProc:  m.activePostProc,
		ActiveEncodes:   m.activePostProc,
		Drive:           m.driveStatus,
		DiskUsage:       usage,
		RipDiskUsage:    ripUsage,
		Capabilities:    m.caps,
		Config:          cfg,
		Jobs:            jobs,
		Timestamp:       time.Now(),
	}
	m.mu.RUnlock()
	return snap
}

// Subscribe returns a notification channel that signals whenever state changes.
func (m *Manager) Subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	m.subMu.Lock()
	m.subs[ch] = struct{}{}
	m.subMu.Unlock()
	return ch, func() {
		m.subMu.Lock()
		delete(m.subs, ch)
		m.subMu.Unlock()
	}
}

func (m *Manager) notifySubscribers() {
	m.subMu.Lock()
	for ch := range m.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	m.subMu.Unlock()
}

func (m *Manager) wakeScheduler() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

func (m *Manager) wakeWatcher() {
	select {
	case m.wakeWatchCh <- struct{}{}:
	default:
	}
}

func (m *Manager) tickerBroadcastLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-m.rootCtx.Done():
			return
		case <-ticker.C:
			m.mu.RLock()
			busy := m.activeDL > 0 || m.activeRip || m.activePostProc > 0 || m.activeCopy
			m.mu.RUnlock()
			if busy {
				m.notifySubscribers()
			}
		}
	}
}

func (m *Manager) driveWatchLoop() {
	defer m.wg.Done()

	for {
		cfg := m.cfgStore.Get()
		interval := time.Duration(cfg.PollIntervalSec) * time.Second
		if interval < time.Second {
			interval = time.Second
		}

		m.pollDriveOnce()

		timer := time.NewTimer(interval)
		select {
		case <-m.rootCtx.Done():
			timer.Stop()
			return
		case <-m.wakeWatchCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (m *Manager) pollDriveOnce() {
	cfg := m.cfgStore.Get()
	probeCtx, cancel := context.WithTimeout(m.rootCtx, 4*time.Second)
	st := m.discRunner.ProbeDrive(probeCtx, cfg.Device)
	cancel()

	var changed bool
	var enqueued bool

	m.mu.Lock()
	prev := m.driveStatus
	m.driveStatus = st
	if prev.Device != st.Device || prev.Connected != st.Connected || prev.State != st.State ||
		prev.DiscLabel != st.DiscLabel || prev.Model != st.Model || prev.Detail != st.Detail {
		changed = true
	}

	m.trackDiscLocked(st)

	if st.State == drive.StateDiscReady && cfg.AutoRip && !m.watchPaused &&
		!m.hasActiveOrQueuedRipLocked() && st.Fingerprint != "" && !m.handled.matches(st) {
		m.handled = discOf(st)
		job := m.newDiscJobLocked(cfg, st, RipRequest{}, "auto")
		m.jobs = append([]*Job{job}, m.jobs...)
		m.jobMap[job.ID] = job
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
		enqueued = true
		changed = true
	}
	m.mu.Unlock()

	if enqueued {
		m.wakeScheduler()
	}
	if changed {
		m.notifySubscribers()
	}
}

func (m *Manager) schedulerLoop() {
	defer m.wg.Done()
	for {
		m.dispatchNext()
		select {
		case <-m.rootCtx.Done():
			return
		case <-m.wakeCh:
		}
	}
}

func (m *Manager) dispatchNext() {
	cfg := m.cfgStore.Get()

	m.mu.Lock()
	defer m.mu.Unlock()

	// 1. Dispatch queued download jobs when queue is not paused.
	if !m.queuePaused {
		for m.activeDL < cfg.MaxConcurrentDownloads {
			var next *Job
			for _, j := range m.jobs {
				if !j.IsDisc() && j.State == StateQueued {
					next = j
					break
				}
			}
			if next == nil {
				break
			}

			ctx, cancel := context.WithCancel(m.rootCtx)
			m.cancels[next.ID] = cancel
			m.activeDL++
			next.State = StateDownloading
			next.Error = ""
			next.StageDetail = "Connecting"
			next.UpdatedAt = time.Now()
			m.normalizeJobOrderLocked()
			_ = m.saveStateLocked()

			jobID := next.ID
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				m.runDownloadAndPostProcess(ctx, jobID)
			}()
		}
	}

	// 2. Dispatch at most 1 queued disc rip job (oldest queued first).
	if !m.activeRip {
		var nextRip *Job
		for i := len(m.jobs) - 1; i >= 0; i-- {
			if m.jobs[i].IsDisc() && m.jobs[i].State == StateQueued {
				nextRip = m.jobs[i]
				break
			}
		}
		if nextRip != nil {
			m.activeRip = true
			jobCtx, cancel := context.WithCancel(m.rootCtx)
			m.cancels[nextRip.ID] = cancel
			if nextRip.Scanned && nextRip.RequestedTitle != nil {
				nextRip.State = StateRipping
				nextRip.StageDetail = fmt.Sprintf("Starting rip of title #%d…", *nextRip.RequestedTitle)
			} else {
				nextRip.State = StateScanning
				nextRip.StageDetail = "Scanning disc with MakeMKV…"
			}
			nextRip.Progress = 0
			nextRip.UpdatedAt = time.Now()
			m.normalizeJobOrderLocked()
			_ = m.saveStateLocked()
			m.wg.Add(1)
			go m.runRipJob(jobCtx, nextRip.ID)
		}
	}

	// 3. Dispatch queued standalone re-encode jobs (from disc rips or manual re-encode clicks).
	for m.activePostProc < cfg.MaxConcurrentEncodes {
		var nextEnc *Job
		for i := len(m.jobs) - 1; i >= 0; i-- {
			if m.jobs[i].State == StateEncodeQueued {
				nextEnc = m.jobs[i]
				break
			}
		}
		if nextEnc == nil {
			break
		}
		m.activePostProc++
		jobCtx, cancel := context.WithCancel(m.rootCtx)
		m.cancels[nextEnc.ID] = cancel
		nextEnc.State = StateAnalyzing
		nextEnc.StageDetail = "Analyzing video…"
		nextEnc.Progress = 0
		nextEnc.UpdatedAt = time.Now()
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
		m.wg.Add(1)
		go m.runEncodeJob(jobCtx, nextEnc.ID)
	}

	// 4. Identify finished rips and copy them into the Jellyfin library.
	m.scheduleJellyfinLocked()

	go m.notifySubscribers()
}

func (m *Manager) runDownloadAndPostProcess(ctx context.Context, jobID string) {
	filePath, dlErr := m.executeDownload(ctx, jobID)

	m.mu.Lock()
	m.activeDL--
	if m.activeDL < 0 {
		m.activeDL = 0
	}
	j, exists := m.jobMap[jobID]
	if !exists {
		delete(m.cancels, jobID)
		m.mu.Unlock()
		m.wakeScheduler()
		return
	}

	if dlErr != nil {
		delete(m.cancels, jobID)
		if j.State != StatePaused && m.rootCtx.Err() == nil {
			j.State = StateFailed
			j.Error = dlErr.Error()
			j.StageDetail = "Download failed"
			j.SpeedBytesPerS = 0
			j.ETASeconds = 0
			j.UpdatedAt = time.Now()
			appendJobLog(j, "Download failed: "+dlErr.Error())
		}
		_ = m.saveStateLocked()
		m.mu.Unlock()
		m.wakeScheduler()
		m.notifySubscribers()
		return
	}

	j.SpeedBytesPerS = 0
	j.ETASeconds = 0
	j.Progress = 100
	j.FilePath = filePath
	j.UpdatedAt = time.Now()
	_ = m.saveStateLocked()
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()

	m.runPostProcess(ctx, jobID, filePath)
}

func (m *Manager) executeDownload(ctx context.Context, jobID string) (string, error) {
	cfg := m.cfgStore.Get()

	m.mu.RLock()
	j, ok := m.jobMap[jobID]
	if !ok {
		m.mu.RUnlock()
		return "", errors.New("job removed")
	}
	rawURL := j.URL
	subdir := j.Subdir
	existingPath := j.FilePath
	initialName := j.Filename
	m.mu.RUnlock()

	destDir := cfg.DownloadDir
	if subdir != "" {
		destDir = filepath.Join(cfg.DownloadDir, subdir)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("create download directory: %w", err)
	}

	if existingPath != "" {
		if st, err := os.Stat(existingPath); err == nil && st.Size() > 0 {
			m.updateJob(jobID, func(job *Job) {
				job.DownloadedBytes = st.Size()
				job.TotalBytes = st.Size()
				job.Progress = 100
				appendJobLog(job, fmt.Sprintf("Using existing downloaded file (%s)", disk.FormatBytes(uint64(st.Size()))))
			})
			return existingPath, nil
		}
	}

	var partPath string
	var resumeOffset int64
	if existingPath != "" {
		candidatePart := existingPath + ".part"
		if st, err := os.Stat(candidatePart); err == nil && st.Size() > 0 {
			partPath = candidatePart
			resumeOffset = st.Size()
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "downgoat/1.0")
	if resumeOffset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", resumeOffset))
	}

	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("http get: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && resumeOffset > 0 {
		resp.Body.Close()
		resumeOffset = 0
		req2, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return "", err
		}
		req2.Header.Set("User-Agent", "downgoat/1.0")
		resp, err = m.client.Do(req2)
		if err != nil {
			return "", fmt.Errorf("http get retry: %w", err)
		}
		defer resp.Body.Close()
	}

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return "", fmt.Errorf("unexpected HTTP status %d %s", resp.StatusCode, resp.Status)
	}

	if resp.StatusCode == http.StatusOK {
		resumeOffset = 0
	}

	filename := resolveFilename(resp, initialName)
	finalPath := existingPath
	if finalPath == "" {
		finalPath = uniqueFilePath(destDir, filename)
	}
	partPath = finalPath + ".part"

	var totalBytes int64
	if resp.ContentLength > 0 {
		totalBytes = resumeOffset + resp.ContentLength
	}

	if totalBytes > resumeOffset {
		remaining := uint64(totalBytes - resumeOffset)
		minBuf := uint64(cfg.MinFreeSpaceMB) * 1024 * 1024
		if _, err := disk.CheckSpace(destDir, remaining, minBuf); err != nil {
			return "", err
		}
	}

	flags := os.O_CREATE | os.O_WRONLY
	if resumeOffset > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	outFile, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return "", fmt.Errorf("open part file: %w", err)
	}

	m.updateJob(jobID, func(job *Job) {
		job.Filename = filepath.Base(finalPath)
		job.FilePath = finalPath
		job.TotalBytes = totalBytes
		job.DownloadedBytes = resumeOffset
		job.StageDetail = "Downloading"
		if resumeOffset > 0 {
			appendJobLog(job, fmt.Sprintf("Resuming download from %s", disk.FormatBytes(uint64(resumeOffset))))
		} else {
			appendJobLog(job, fmt.Sprintf("Downloading %s (%s)", filepath.Base(finalPath), formatKnownSize(totalBytes)))
		}
	})

	var downloaded atomic.Int64
	downloaded.Store(resumeOffset)

	speedDone := make(chan struct{})
	go func() {
		defer close(speedDone)
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()

		lastBytes := resumeOffset
		lastTime := time.Now()
		var smoothSpeed float64

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				cur := downloaded.Load()
				dt := now.Sub(lastTime).Seconds()
				if dt > 0 {
					inst := float64(cur-lastBytes) / dt
					if smoothSpeed == 0 {
						smoothSpeed = inst
					} else {
						smoothSpeed = smoothSpeed*0.6 + inst*0.4
					}
					lastBytes = cur
					lastTime = now
				}

				speed := int64(smoothSpeed)
				var eta int64
				var pct float64
				if totalBytes > 0 {
					pct = (float64(cur) / float64(totalBytes)) * 100.0
					if pct > 100 {
						pct = 100
					}
					if speed > 0 && cur < totalBytes {
						eta = (totalBytes - cur) / speed
					}
				}

				m.mu.Lock()
				if job, ok := m.jobMap[jobID]; ok && job.State == StateDownloading {
					job.DownloadedBytes = cur
					job.SpeedBytesPerS = speed
					job.ETASeconds = eta
					job.Progress = pct
					job.UpdatedAt = now
				}
				m.mu.Unlock()
			}
		}
	}()

	limitedReader := m.limiter.WrapReader(ctx, resp.Body, func(n int) {
		downloaded.Add(int64(n))
	})

	buf := make([]byte, 128*1024)
	_, copyErr := io.CopyBuffer(outFile, limitedReader, buf)
	closeErr := outFile.Close()

	select {
	case <-speedDone:
	default:
	}

	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}

	if err := os.Rename(partPath, finalPath); err != nil {
		return "", fmt.Errorf("finalize download: %w", err)
	}

	finalSize := downloaded.Load()
	m.updateJob(jobID, func(job *Job) {
		job.DownloadedBytes = finalSize
		if job.TotalBytes == 0 {
			job.TotalBytes = finalSize
		}
		job.Progress = 100
		appendJobLog(job, fmt.Sprintf("Download complete (%s)", disk.FormatBytes(uint64(finalSize))))
	})

	return finalPath, nil
}

func (m *Manager) runPostProcess(ctx context.Context, jobID string, downloadedPath string) {
	for {
		cfg := m.cfgStore.Get()
		m.mu.Lock()
		if m.activePostProc < cfg.MaxConcurrentEncodes {
			m.activePostProc++
			m.mu.Unlock()
			break
		}
		if j, ok := m.jobMap[jobID]; ok {
			j.StageDetail = "Waiting for post-processing slot"
		}
		m.mu.Unlock()

		select {
		case <-ctx.Done():
			m.cleanupCancel(jobID)
			return
		case <-time.After(300 * time.Millisecond):
		}
	}

	defer func() {
		m.mu.Lock()
		m.activePostProc--
		if m.activePostProc < 0 {
			m.activePostProc = 0
		}
		delete(m.cancels, jobID)
		_ = m.saveStateLocked()
		m.mu.Unlock()
		m.wakeScheduler()
		m.notifySubscribers()
	}()

	cfg := m.cfgStore.Get()
	m.mu.RLock()
	jobAutoExtract := cfg.AutoExtract
	jobAutoReencode := cfg.AutoReencode
	jobReencodeAudio := cfg.ReencodeAudio
	jobKeepOriginal := cfg.KeepOriginal
	jobOutputSuffix := cfg.OutputSuffix
	if j, ok := m.jobMap[jobID]; ok {
		jobAutoExtract = j.AutoExtract
		jobAutoReencode = j.AutoReencode
		jobReencodeAudio = j.ReencodeAudio
		jobKeepOriginal = j.KeepOriginal
		if j.OutputSuffix != "" {
			jobOutputSuffix = j.OutputSuffix
		}
	}
	m.mu.RUnlock()

	candidateFiles := []string{downloadedPath}

	if jobAutoExtract && extract.IsZipFile(downloadedPath) {
		m.updateJob(jobID, func(job *Job) {
			job.State = StateExtracting
			job.Progress = 0
			job.StageDetail = "Inspecting ZIP & checking disk space"
			appendJobLog(job, "ZIP archive detected — checking uncompressed size and disk space")
		})

		info, err := extract.InspectZip(downloadedPath)
		if err != nil {
			m.failJob(jobID, fmt.Errorf("ZIP inspect failed: %w", err))
			return
		}
		m.updateJob(jobID, func(job *Job) {
			appendJobLog(job, fmt.Sprintf("ZIP contains %d file(s), %s uncompressed",
				info.FileCount, disk.FormatBytes(info.TotalUncompressedBytes)))
		})

		destDir := filepath.Dir(downloadedPath)
		minBuf := uint64(cfg.MinFreeSpaceMB) * 1024 * 1024
		res, err := extract.ExtractZip(ctx, downloadedPath, destDir, minBuf, func(done, total uint64, curFile string) {
			pct := 0.0
			if total > 0 {
				pct = (float64(done) / float64(total)) * 100.0
			}
			m.mu.Lock()
			if job, ok := m.jobMap[jobID]; ok {
				job.Progress = pct
				job.StageDetail = fmt.Sprintf("Extracting %s (%.0f%%)", filepath.Base(curFile), pct)
				job.UpdatedAt = time.Now()
			}
			m.mu.Unlock()
		})
		if err != nil {
			m.failJob(jobID, fmt.Errorf("extraction failed: %w", err))
			return
		}

		candidateFiles = res.ExtractedFiles
		m.updateJob(jobID, func(job *Job) {
			job.ExtractedFiles = res.ExtractedFiles
			job.Progress = 100
			appendJobLog(job, fmt.Sprintf("Extracted %d file(s) (%s) to %s",
				len(res.ExtractedFiles), disk.FormatBytes(res.TotalBytes), res.TargetDir))
		})

		if cfg.DeleteArchiveOnExtract {
			if err := os.Remove(downloadedPath); err == nil {
				m.updateJob(jobID, func(job *Job) {
					appendJobLog(job, "Removed source archive after verified extraction")
				})
			}
		}
	}

	// Start Jellyfin title lookup in parallel with any re-encoding when auto-copy is enabled.
	if c := m.cfgStore.Get(); c.JellyfinAutoCopy && c.JellyfinEnabled() {
		startedLookup := false
		m.updateJob(jobID, func(job *Job) {
			if job.Jellyfin == nil && job.jellyfinSource() != "" {
				job.Jellyfin = &JellyfinTask{Status: JellyfinLookup, MediaType: jellyfin.MediaMovie}
				startedLookup = true
			}
		})
		if startedLookup {
			m.wakeScheduler()
		}
	}

	if jobAutoReencode {
		var videos []string
		for _, f := range candidateFiles {
			if media.IsVideoFile(f) {
				videos = append(videos, f)
			}
		}

		if len(videos) > 0 {
			m.mu.RLock()
			mediaCaps := m.caps.Capabilities
			m.mu.RUnlock()

			jobCfg := cfg
			jobCfg.ReencodeAudio = jobReencodeAudio

			for idx, vpath := range videos {
				if err := ctx.Err(); err != nil {
					m.failJob(jobID, errors.New("Cancelled during video processing"))
					return
				}

				m.updateJob(jobID, func(job *Job) {
					job.State = StateAnalyzing
					job.Progress = 0
					job.StageDetail = fmt.Sprintf("Analyzing video %d/%d: %s", idx+1, len(videos), filepath.Base(vpath))
				})

				procOpts := media.ProcessOptions{
					CopyAudio:    !jobReencodeAudio,
					KeepOriginal: jobKeepOriginal,
				}
				if jobKeepOriginal {
					sfx := sanitizeSuffix(jobOutputSuffix)
					if sfx == "" {
						sfx = "_encoded"
					}
					procOpts.OutputSuffix = sfx
				}
				report, err := media.ProcessVideoWithOptions(
					ctx,
					vpath,
					jobCfg,
					mediaCaps,
					procOpts,
					func(stage string, pct float64, detail string) {
						m.mu.Lock()
						if job, ok := m.jobMap[jobID]; ok {
							switch stage {
							case "analyzing":
								job.State = StateAnalyzing
							case "encoding":
								job.State = StateEncoding
							case "verifying":
								job.State = StateVerifying
							}
							job.Progress = pct
							job.StageDetail = detail
							job.UpdatedAt = time.Now()
						}
						m.mu.Unlock()
					},
					func(msg string) {
						m.updateJob(jobID, func(job *Job) {
							appendJobLog(job, msg)
						})
					},
				)

				if report != nil {
					m.updateJob(jobID, func(job *Job) {
						job.MediaReports = append(job.MediaReports, report)
						if report.Status == "encoded" && len(videos) == 1 {
							job.FilePath = report.OutputPath
							job.OutputPath = report.OutputPath
							job.Filename = filepath.Base(report.OutputPath)
						}
					})
				}

				if err != nil {
					m.updateJob(jobID, func(job *Job) {
						appendJobLog(job, fmt.Sprintf("Video post-processing warning for %s: %v (kept original)", filepath.Base(vpath), err))
					})
				}
			}
		}
	}

	now := time.Now()
	m.updateJob(jobID, func(job *Job) {
		job.State = StateCompleted
		job.Progress = 100
		job.CompletedAt = &now
		if len(job.MediaReports) > 0 {
			last := job.MediaReports[len(job.MediaReports)-1]
			job.StageDetail = last.Summary
		} else if len(job.ExtractedFiles) > 0 {
			job.StageDetail = fmt.Sprintf("Extracted %d file(s)", len(job.ExtractedFiles))
		} else {
			job.StageDetail = "Completed"
		}
		appendJobLog(job, "Job completed")
	})
}

func (m *Manager) runRipJob(ctx context.Context, id string) {
	defer m.wg.Done()
	defer func() {
		m.mu.Lock()
		m.activeRip = false
		delete(m.cancels, id)
		_ = m.saveStateLocked()
		m.mu.Unlock()
		m.wakeScheduler()
		m.notifySubscribers()
	}()

	cfg := m.cfgStore.Get()
	ripDir := cfg.EffectiveRipDir()
	if err := makemkv.SyncKey(cfg.MakeMKVKey); err != nil {
		m.appendLog(id, fmt.Sprintf("MakeMKV key sync warning: %v", err))
	}

	m.mu.RLock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.RUnlock()
		return
	}
	device := j.Device
	discLabel := j.DiscLabel
	customName := j.CustomName
	reqTitle := j.RequestedTitle
	alreadyScanned := j.Scanned
	scanMinLen := j.ScanMinLength
	existingTitles := append([]makemkv.TitleInfo(nil), j.Titles...)
	existingMovieName := j.MovieName
	m.mu.RUnlock()

	var (
		chosen    makemkv.TitleInfo
		reason    string
		movieName string
		minLen    int
		errs      readErrors
	)

	if !alreadyScanned {
		m.appendLog(id, fmt.Sprintf("Scanning optical disc on %s (min title %ds)", device, cfg.MinTitleLengthSec))
		m.notifySubscribers()

		discInfo, err := m.discRunner.ScanDisc(
			ctx,
			cfg.MakeMKVBin,
			device,
			cfg.MinTitleLengthSec,
			func(pct float64, detail string) {
				m.updateJob(id, func(job *Job) {
					job.Progress = pct
					if detail != "" {
						job.StageDetail = detail
					}
				})
			},
			func(msg string) {
				errs.add(msg)
				m.appendLog(id, msg)
			},
		)
		if err != nil {
			m.failDisc(ctx, id, cfg.EjectBin, device, errs.explain(err))
			return
		}

		minLen = discInfo.MinLength
		recTitle, recReason, selErr := makemkv.SelectMainTitle(discInfo.Titles, discInfo.MinLength)
		if selErr != nil {
			m.failDisc(ctx, id, cfg.EjectBin, device, selErr)
			return
		}

		titles := make([]makemkv.TitleInfo, len(discInfo.Titles))
		copy(titles, discInfo.Titles)
		for i := range titles {
			if titles[i].ID == recTitle.ID {
				titles[i].Recommended = true
			}
		}

		movieName = customName
		if strings.TrimSpace(movieName) == "" {
			movieName = discInfo.DisplayName(discLabel)
		}

		m.mu.RLock()
		pickTitle := false
		if job, ok := m.jobMap[id]; ok {
			pickTitle = job.PickTitle
		}
		m.mu.RUnlock()

		if pickTitle && reqTitle == nil {
			recCopy := recTitle
			recCopy.Recommended = true
			recCopy.SelectionReason = recReason
			m.mu.Lock()
			if job, ok := m.jobMap[id]; ok {
				job.DiscType = discInfo.DiscType
				if discInfo.VolumeName != "" && job.DiscLabel == "" {
					job.DiscLabel = discInfo.VolumeName
				}
				job.MovieName = movieName
				job.Filename = movieName
				job.Titles = titles
				job.SelectedTitle = &recCopy
				job.SelectionReason = recReason
				job.ScanMinLength = minLen
				job.Scanned = true
				job.State = StateAwaitingSelection
				job.Progress = 100
				job.StageDetail = fmt.Sprintf("Scan complete (%d titles) — select a title to rip", len(titles))
				job.UpdatedAt = time.Now()
				appendJobLog(job, fmt.Sprintf("Scan complete: %d title(s) found (recommended #%d: %s) — awaiting selection", len(titles), recTitle.ID, recReason))
				_ = m.saveStateLocked()
			}
			m.mu.Unlock()
			m.notifySubscribers()
			return
		}

		if reqTitle != nil {
			found := false
			for _, t := range titles {
				if t.ID == *reqTitle {
					chosen = t
					reason = fmt.Sprintf("Manually selected title #%d", t.ID)
					found = true
					break
				}
			}
			if !found {
				m.failJob(id, fmt.Errorf("requested title #%d not found on disc", *reqTitle))
				return
			}
		} else {
			chosen = recTitle
			reason = recReason
		}

		for i := range titles {
			if titles[i].ID == chosen.ID {
				titles[i].Selected = true
				titles[i].SelectionReason = reason
			}
		}
		chosen.Selected = true
		chosen.SelectionReason = reason

		m.updateJob(id, func(job *Job) {
			job.DiscType = discInfo.DiscType
			if discInfo.VolumeName != "" && job.DiscLabel == "" {
				job.DiscLabel = discInfo.VolumeName
			}
			job.MovieName = movieName
			job.Filename = movieName
			job.Titles = titles
			chosenCopy := chosen
			job.SelectedTitle = &chosenCopy
			job.SelectionReason = reason
			job.ScanMinLength = minLen
			job.Scanned = true
			job.TotalBytes = chosen.SizeBytes
			job.State = StateRipping
			job.Progress = 0
			job.StageDetail = fmt.Sprintf("Ripping title #%d (%s)", chosen.ID, chosen.Duration)
		})
		m.appendLog(id, fmt.Sprintf("Selected title #%d: %s — %s", chosen.ID, movieName, reason))
		m.notifySubscribers()
	} else {
		minLen = scanMinLen
		movieName = existingMovieName
		found := false
		if reqTitle != nil {
			for _, t := range existingTitles {
				if t.ID == *reqTitle {
					chosen = t
					reason = fmt.Sprintf("Selected title #%d (%s)", t.ID, t.Duration)
					found = true
					break
				}
			}
		}
		if !found {
			m.failJob(id, fmt.Errorf("selected title not found in scanned titles"))
			return
		}
		m.updateJob(id, func(job *Job) {
			job.TotalBytes = chosen.SizeBytes
			job.State = StateRipping
			job.Progress = 0
			job.StageDetail = fmt.Sprintf("Ripping title #%d (%s)", chosen.ID, chosen.Duration)
		})
		m.notifySubscribers()
	}

	minBuf := uint64(cfg.MinFreeSpaceMB) * 1024 * 1024
	if chosen.SizeBytes > 0 {
		if _, err := disk.CheckSpace(ripDir, uint64(chosen.SizeBytes), minBuf); err != nil {
			m.failJob(id, err)
			return
		}
	}

	ripRes, err := m.discRunner.RipTitle(
		ctx,
		cfg.MakeMKVBin,
		device,
		minLen,
		chosen,
		movieName,
		ripDir,
		cfg.CreateMovieSubdir,
		func(pct float64, detail string, written, speed, eta int64) {
			m.updateJob(id, func(job *Job) {
				job.Progress = pct
				if detail != "" {
					job.StageDetail = detail
				}
				job.DownloadedBytes = written
				job.WrittenBytes = written
				job.SpeedBytesPerS = speed
				job.ETASeconds = eta
			})
		},
		func(msg string) {
			errs.add(msg)
			m.appendLog(id, msg)
		},
	)
	if err != nil {
		m.failDisc(ctx, id, cfg.EjectBin, device, errs.explain(err))
		return
	}

	var doEject, doReencode bool
	m.mu.Lock()
	if job, ok := m.jobMap[id]; ok {
		job.RippedPath = ripRes.OutputPath
		job.OutputPath = ripRes.OutputPath
		job.FilePath = ripRes.OutputPath
		job.Filename = filepath.Base(ripRes.OutputPath)
		job.DownloadedBytes = ripRes.SizeBytes
		job.WrittenBytes = ripRes.SizeBytes
		if job.TotalBytes <= 0 {
			job.TotalBytes = ripRes.SizeBytes
		}
		job.SpeedBytesPerS = 0
		job.ETASeconds = 0
		doEject = job.AutoEject
		doReencode = job.AutoReencode
		appendJobLog(job, fmt.Sprintf("Rip complete: %s (%s)", ripRes.OutputPath, disk.FormatBytes(uint64(maxInt64(ripRes.SizeBytes, 0)))))
		if c := m.cfgStore.Get(); c.JellyfinAutoCopy && c.JellyfinEnabled() && job.Jellyfin == nil {
			job.Jellyfin = &JellyfinTask{Status: JellyfinLookup, MediaType: jellyfin.MediaMovie}
		}

		if doReencode {
			job.State = StateEncodeQueued
			job.Progress = 0
			job.StageDetail = "Queued for re-encode"
		} else {
			now := time.Now()
			job.State = StateCompleted
			job.Progress = 100
			job.StageDetail = "Rip complete"
			job.CompletedAt = &now
		}
		job.UpdatedAt = time.Now()
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
	}
	m.mu.Unlock()

	if doEject {
		m.ejectAfterJob(id, cfg.EjectBin, device)
	}

	m.notifySubscribers()
}

// runEncodeJob runs in-process QSV low-power + VMAF video re-encoding for StateEncodeQueued jobs.
func (m *Manager) runEncodeJob(ctx context.Context, id string) {
	defer m.wg.Done()
	defer func() {
		m.mu.Lock()
		m.activePostProc--
		if m.activePostProc < 0 {
			m.activePostProc = 0
		}
		delete(m.cancels, id)
		_ = m.saveStateLocked()
		m.mu.Unlock()
		m.wakeScheduler()
		m.notifySubscribers()
	}()

	cfg := m.cfgStore.Get()

	m.mu.RLock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.RUnlock()
		return
	}
	filePath := j.RippedPath
	if filePath == "" {
		filePath = j.OutputPath
	}
	if filePath == "" {
		filePath = j.FilePath
	}
	reencodeAudio := j.ReencodeAudio
	keepOriginal := j.KeepOriginal
	outputSuffix := j.OutputSuffix
	mediaCaps := m.caps.Capabilities
	m.mu.RUnlock()

	if filePath == "" {
		m.failJob(id, fmt.Errorf("missing file path for re-encode"))
		return
	}

	jobCfg := cfg
	jobCfg.ReencodeAudio = reencodeAudio

	procOpts := media.ProcessOptions{
		CopyAudio:    !reencodeAudio,
		KeepOriginal: keepOriginal,
	}
	if keepOriginal {
		sfx := sanitizeSuffix(outputSuffix)
		if sfx == "" {
			sfx = "_encoded"
		}
		procOpts.OutputSuffix = sfx
	}

	m.appendLog(id, fmt.Sprintf("Starting QSV/VMAF re-encode (preset=%s, vmaf>=%.1f, min_savings=%.0f%%, audio=%s, keep_original=%v)",
		jobCfg.QSVPreset, jobCfg.VMAFTarget, jobCfg.MinSavingsPercent,
		map[bool]string{true: "opus", false: "copy"}[reencodeAudio], keepOriginal))
	m.notifySubscribers()

	report, err := media.ProcessVideoWithOptions(
		ctx,
		filePath,
		jobCfg,
		mediaCaps,
		procOpts,
		func(stage string, pct float64, detail string) {
			m.mu.Lock()
			if job, ok := m.jobMap[id]; ok {
				switch stage {
				case "analyzing":
					job.State = StateAnalyzing
				case "encoding":
					job.State = StateEncoding
				case "verifying":
					job.State = StateVerifying
				}
				job.Progress = pct
				if detail != "" {
					job.StageDetail = detail
				}
				job.UpdatedAt = time.Now()
			}
			m.mu.Unlock()
		},
		func(msg string) {
			m.appendLog(id, msg)
		},
	)
	if err != nil {
		if report != nil {
			m.updateJob(id, func(job *Job) {
				job.MediaReports = append(job.MediaReports, report)
			})
		}
		m.failJob(id, err)
		return
	}

	now := time.Now()
	m.mu.Lock()
	if job, ok := m.jobMap[id]; ok {
		if report != nil {
			job.MediaReports = append(job.MediaReports, report)
			if report.OutputPath != "" {
				job.OutputPath = report.OutputPath
				if !job.IsDisc() || report.Status == "encoded" {
					job.FilePath = report.OutputPath
				}
			}
			if report.NewSize > 0 {
				job.WrittenBytes = report.NewSize
				job.DownloadedBytes = report.NewSize
			}
		}
		job.State = StateCompleted
		job.Progress = 100
		if report != nil && report.Summary != "" {
			job.StageDetail = report.Summary
			appendJobLog(job, "re-encode: "+report.Summary)
		} else {
			job.StageDetail = "Completed"
		}
		job.CompletedAt = &now
		job.UpdatedAt = now
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
	}
	m.mu.Unlock()
	m.notifySubscribers()
}

func (m *Manager) cleanupCancel(jobID string) {
	m.mu.Lock()
	delete(m.cancels, jobID)
	m.mu.Unlock()
}

func (m *Manager) failJob(id string, err error) {
	msg := err.Error()
	if errors.Is(err, context.Canceled) {
		msg = "Canceled"
	}
	m.mu.Lock()
	if job, ok := m.jobMap[id]; ok {
		job.State = StateFailed
		job.Error = msg
		job.StageDetail = "Failed"
		job.SpeedBytesPerS = 0
		job.ETASeconds = 0
		job.UpdatedAt = time.Now()
		appendJobLog(job, "ERROR: "+msg)
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
	}
	m.mu.Unlock()
	m.notifySubscribers()
}

func (m *Manager) updateJob(jobID string, fn func(*Job)) {
	m.mu.Lock()
	if j, ok := m.jobMap[jobID]; ok {
		fn(j)
		j.UpdatedAt = time.Now()
		m.normalizeJobOrderLocked()
		_ = m.saveStateLocked()
	}
	m.mu.Unlock()
	m.notifySubscribers()
}

func (m *Manager) appendLog(id, line string) {
	m.mu.Lock()
	if job, ok := m.jobMap[id]; ok {
		appendJobLog(job, line)
		job.UpdatedAt = time.Now()
	}
	m.mu.Unlock()
}

func (m *Manager) hasActiveOrQueuedRipLocked() bool {
	if m.activeRip {
		return true
	}
	for _, j := range m.jobs {
		if j.IsDisc() && (j.State == StateQueued || j.State == StateScanning || j.State == StateAwaitingSelection || j.State == StateRipping) {
			return true
		}
	}
	return false
}

func (m *Manager) newDiscJobLocked(cfg config.Config, st drive.Status, req RipRequest, triggeredBy string) *Job {
	pickTitle := cfg.PickTitle
	if req.PickTitle != nil {
		pickTitle = *req.PickTitle
	}
	autoEject := cfg.AutoEject
	if req.AutoEject != nil {
		autoEject = *req.AutoEject
	}
	autoReencode := cfg.AutoReencode
	if req.AutoReencode != nil {
		autoReencode = *req.AutoReencode
	}
	reencodeAudio := cfg.ReencodeAudio
	if req.ReencodeAudio != nil {
		reencodeAudio = *req.ReencodeAudio
	}
	keepOriginal := cfg.KeepOriginal
	if req.KeepOriginal != nil {
		keepOriginal = *req.KeepOriginal
	}
	outputSuffix := cfg.OutputSuffix
	if req.OutputSuffix != nil {
		outputSuffix = sanitizeSuffix(*req.OutputSuffix)
	}
	if outputSuffix == "" {
		outputSuffix = "_encoded"
	}

	movieName := strings.TrimSpace(req.MovieName)
	customName := movieName
	if movieName == "" {
		if st.DiscLabel != "" {
			movieName = st.DiscLabel
		} else {
			movieName = "Optical Disc"
		}
	}

	now := time.Now()
	job := &Job{
		ID:              newID(),
		Type:            JobTypeDisc,
		Filename:        movieName,
		Device:          st.Device,
		DiscFingerprint: st.Fingerprint,
		DiscLabel:       st.DiscLabel,
		MovieName:       movieName,
		CustomName:      customName,
		RequestedTitle:  req.TitleID,
		PickTitle:       pickTitle,
		State:           StateQueued,
		StageDetail:     "Queued",
		AutoEject:       autoEject,
		AutoReencode:    autoReencode,
		ReencodeAudio:   reencodeAudio,
		KeepOriginal:    keepOriginal,
		OutputSuffix:    outputSuffix,
		TriggeredBy:     triggeredBy,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	appendJobLog(job, fmt.Sprintf("Disc detected on %s (%s) — triggered=%s, reencode=%v, eject=%v",
		st.Device, movieName, triggeredBy, autoReencode, autoEject))
	return job
}

func (m *Manager) loadState() {
	data, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var saved []*Job
	if err := json.Unmarshal(data, &saved); err != nil {
		return
	}
	for _, j := range saved {
		if j == nil || j.ID == "" {
			continue
		}
		if j.Type == "" {
			if j.Device != "" || j.DiscFingerprint != "" {
				j.Type = JobTypeDisc
			} else {
				j.Type = JobTypeDownload
			}
		}
		switch j.State {
		case StateDownloading:
			j.State = StateQueued
			j.SpeedBytesPerS = 0
			j.ETASeconds = 0
			j.StageDetail = "Resuming after restart"
		case StateQueued, StateScanning, StateRipping:
			if j.IsDisc() {
				j.State = StateFailed
				j.Error = interruptedByRestart
				j.StageDetail = "Interrupted"
				j.SpeedBytesPerS = 0
				j.ETASeconds = 0
			}
		case StateExtracting, StateAnalyzing, StateEncoding, StateVerifying:
			if j.IsDisc() && j.RippedPath != "" {
				if _, err := os.Stat(j.RippedPath); err == nil {
					j.State = StateEncodeQueued
					j.StageDetail = "Re-queued after restart"
					j.Progress = 0
				} else {
					j.State = StateFailed
					j.Error = interruptedByRestart
					j.StageDetail = "Interrupted"
				}
			} else {
				j.State = StateFailed
				j.Error = "interrupted by restart; click retry to resume post-processing"
				j.StageDetail = "Interrupted"
			}
		}
		if j.Jellyfin != nil && j.Jellyfin.Status == JellyfinCopying {
			j.Jellyfin.Status = JellyfinReady
			j.Jellyfin.Progress = 0
		}
		m.jobs = append(m.jobs, j)
		m.jobMap[j.ID] = j
	}
}

func (m *Manager) saveStateLocked() error {
	data, err := json.MarshalIndent(m.jobs, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.statePath)
}

func appendJobLog(j *Job, msg string) {
	line := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), msg)
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > maxJobLogs {
		j.Logs = j.Logs[len(j.Logs)-maxJobLogs:]
	}
}

func cloneJob(j *Job) *Job {
	cp := *j
	if j.ExtractedFiles != nil {
		cp.ExtractedFiles = append([]string(nil), j.ExtractedFiles...)
	}
	if j.Logs != nil {
		cp.Logs = append([]string(nil), j.Logs...)
	}
	if j.MediaReports != nil {
		cp.MediaReports = append([]*media.ProcessReport(nil), j.MediaReports...)
	}
	if j.RequestedTitle != nil {
		v := *j.RequestedTitle
		cp.RequestedTitle = &v
	}
	if j.Titles != nil {
		cp.Titles = append([]makemkv.TitleInfo(nil), j.Titles...)
	}
	if j.SelectedTitle != nil {
		t := *j.SelectedTitle
		cp.SelectedTitle = &t
	}
	if j.CompletedAt != nil {
		t := *j.CompletedAt
		cp.CompletedAt = &t
	}
	if j.Jellyfin != nil {
		t := *j.Jellyfin
		t.Candidates = append([]jellyfin.Match(nil), t.Candidates...)
		cp.Jellyfin = &t
	}
	return &cp
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func sanitizeSuffix(s string) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("/", "", "\\", "", "\x00", "", "..", "").Replace(s)
	return s
}

func sanitizeSubdir(sub string) (string, error) {
	sub = strings.TrimSpace(sub)
	if sub == "" {
		return "", nil
	}
	sub = strings.ReplaceAll(sub, "\\", "/")
	clean := filepath.ToSlash(filepath.Clean(sub))
	if strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid subdir %q", sub)
	}
	if clean == "." {
		return "", nil
	}
	return clean, nil
}

func filenameFromURL(u *url.URL) string {
	base := path.Base(u.Path)
	if decoded, err := url.PathUnescape(base); err == nil {
		base = decoded
	}
	base = sanitizeFilename(base)
	if base == "" || base == "." || base == "/" {
		return "download.bin"
	}
	return base
}

func resolveFilename(resp *http.Response, fallback string) string {
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if fn := sanitizeFilename(params["filename"]); fn != "" {
				return fn
			}
		}
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if fn := filenameFromURL(resp.Request.URL); fn != "download.bin" {
			return fn
		}
	}
	if fn := sanitizeFilename(fallback); fn != "" {
		return fn
	}
	return "download.bin"
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.ReplaceAll(name, "\x00", "")
	if name == "." || name == ".." || name == "/" {
		return ""
	}
	return name
}

func uniqueFilePath(dir, filename string) string {
	candidate := filepath.Join(dir, filename)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	for i := 1; i < 1000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s_%d%s", stem, time.Now().Unix(), ext))
}

func formatKnownSize(b int64) string {
	if b <= 0 {
		return "unknown size"
	}
	return disk.FormatBytes(uint64(b))
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
