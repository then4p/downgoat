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
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
	"downgoat/internal/extract"
	"downgoat/internal/media"
	"downgoat/internal/ratelimit"
)

const maxJobLogs = 80

// Manager orchestrates the download queue, rate limiting, extraction, and media re-encoding.
type Manager struct {
	cfgStore *config.Store
	limiter  *ratelimit.Limiter
	caps     media.Capabilities
	client   *http.Client

	mu             sync.RWMutex
	jobs           []*Job
	jobMap         map[string]*Job
	cancels        map[string]context.CancelFunc
	queuePaused    bool
	activeDL       int
	activePostProc int
	statePath      string

	wakeCh  chan struct{}
	subMu   sync.Mutex
	subs    map[chan struct{}]struct{}
	rootCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewManager initializes the queue manager, loads persisted state, and probes media capabilities.
func NewManager(cfgStore *config.Store) (*Manager, error) {
	cfg := cfgStore.Get()
	probeCtx, cancelProbe := context.WithTimeout(context.Background(), 10*time.Second)
	caps := media.CheckCapabilities(probeCtx, cfg.FFmpegBin, cfg.FFprobeBin)
	cancelProbe()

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
		cfgStore:  cfgStore,
		limiter:   ratelimit.New(cfg.RateLimitBytesPerSec),
		caps:      caps,
		client:    &http.Client{Transport: transport},
		jobMap:    make(map[string]*Job),
		cancels:   make(map[string]context.CancelFunc),
		statePath: filepath.Join(cfg.StateDir, "jobs.json"),
		wakeCh:    make(chan struct{}, 1),
		subs:      make(map[chan struct{}]struct{}),
		rootCtx:   rootCtx,
		cancel:    cancel,
	}

	m.loadState()

	m.wg.Add(2)
	go m.schedulerLoop()
	go m.tickerBroadcastLoop()

	return m, nil
}

// Close gracefully stops active downloads and persists state.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
	m.mu.Lock()
	_ = m.saveStateLocked()
	m.mu.Unlock()
}

// Capabilities returns detected ffmpeg/QSV/VMAF capabilities.
func (m *Manager) Capabilities() media.Capabilities {
	return m.caps
}

// RefreshCapabilities re-probes hardware/ffmpeg capabilities.
func (m *Manager) RefreshCapabilities(ctx context.Context) media.Capabilities {
	cfg := m.cfgStore.Get()
	caps := media.CheckCapabilities(ctx, cfg.FFmpegBin, cfg.FFprobeBin)
	m.mu.Lock()
	m.caps = caps
	m.mu.Unlock()
	m.notifySubscribers()
	return caps
}

// UpdateConfig updates runtime settings, live rate limit, and wakes scheduler if concurrency increased.
func (m *Manager) UpdateConfig(fn func(*config.Config)) (config.Config, error) {
	updated, err := m.cfgStore.Update(fn)
	if err != nil {
		return updated, err
	}
	m.limiter.SetLimit(updated.RateLimitBytesPerSec)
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

// SetQueuePaused pauses or resumes starting new queued jobs (and pauses active downloads if paused).
func (m *Manager) SetQueuePaused(paused bool) {
	m.mu.Lock()
	m.queuePaused = paused
	if paused {
		for id, j := range m.jobMap {
			if j.State == StateDownloading {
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
			if j.State == StatePaused {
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
	case StateDownloading, StateExtracting, StateAnalyzing, StateEncoding, StateVerifying:
		return true
	default:
		return false
	}
}

func isQueueableState(s JobState) bool {
	return s == StateQueued || s == StatePaused
}

// UpdateJobOptions updates per-job post-processing flags while a job has not yet started post-processing.
func (m *Manager) UpdateJobOptions(id string, upd JobOptionsUpdate) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	j, ok := m.jobMap[id]
	if !ok {
		return nil, fmt.Errorf("job not found")
	}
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
	if j.OutputSuffix == "" {
		j.OutputSuffix = "_encoded"
	}
	j.UpdatedAt = time.Now()
	_ = m.saveStateLocked()
	cp := cloneJob(j)
	m.notifySubscribers()
	return cp, nil
}

// PauseJob pauses a queued or active download.
func (m *Manager) PauseJob(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	j, ok := m.jobMap[id]
	if !ok {
		return fmt.Errorf("job not found")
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

// ResumeJob resumes a paused or failed job.
func (m *Manager) ResumeJob(id string) error {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("job not found")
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

// DeleteJob cancels (if active) and removes a job from the queue. If deleteFiles is true, removes downloaded files too.
func (m *Manager) DeleteJob(id string, deleteFiles bool) error {
	m.mu.Lock()
	j, ok := m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("job not found")
	}
	if cf, ok := m.cancels[id]; ok {
		cf()
	}
	filePath := j.FilePath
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

	if deleteFiles && filePath != "" {
		_ = os.Remove(filePath + ".part")
		_ = os.Remove(filePath)
	}

	m.wakeScheduler()
	m.notifySubscribers()
	return nil
}

// ClearCompleted removes all completed jobs from the list (keeping files on disk).
func (m *Manager) ClearCompleted() int {
	m.mu.Lock()
	removed := 0
	kept := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		if j.State == StateCompleted {
			delete(m.jobMap, j.ID)
			removed++
		} else {
			kept = append(kept, j)
		}
	}
	m.jobs = kept
	_ = m.saveStateLocked()
	m.mu.Unlock()
	m.notifySubscribers()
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

	m.mu.RLock()
	jobs := make([]*Job, 0, len(m.jobs))
	var totalSpeed int64
	for _, j := range m.jobs {
		jobs = append(jobs, cloneJob(j))
		if j.State == StateDownloading {
			totalSpeed += j.SpeedBytesPerS
		}
	}
	snap := Snapshot{
		QueuePaused:     m.queuePaused,
		TotalSpeedBytes: totalSpeed,
		RateLimitBytes:  m.limiter.Limit(),
		ActiveDownloads: m.activeDL,
		ActivePostProc:  m.activePostProc,
		DiskUsage:       usage,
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
			busy := m.activeDL > 0 || m.activePostProc > 0
			m.mu.RUnlock()
			if busy {
				m.notifySubscribers()
			}
		}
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
	if m.queuePaused {
		m.mu.Unlock()
		return
	}

	// Pick queued jobs in top-to-bottom queue order (respecting user reordering).
	for m.activeDL < cfg.MaxConcurrentDownloads {
		var next *Job
		for _, j := range m.jobs {
			if j.State == StateQueued {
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
	m.mu.Unlock()
	m.notifySubscribers()
}

func (m *Manager) runDownloadAndPostProcess(ctx context.Context, jobID string) {
	filePath, dlErr := m.executeDownload(ctx, jobID)

	// Release download worker slot immediately so next download can begin while post-processing runs.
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

	// Post-processing stage (ZIP extraction + video QSV/VMAF re-encoding).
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

	// If file already completed on disk (e.g., retrying post-processing after failure), reuse it!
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

	// Check if a .part file already exists for HTTP Range resume.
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
		// Retry without Range from offset 0.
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

	// Resolve final filename from Content-Disposition or final redirected URL.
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

	// Pre-check disk space if content length is known.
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

	// Background speed & progress sampler.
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

	// Wait briefly for speed goroutine to notice context or return when we finish.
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
	// Wait for an available post-processing slot (so QSV encodes run orderly).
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

	// Step 1: Automatic ZIP extraction with disk space check (per-job toggle).
	if jobAutoExtract && extract.IsZipFile(downloadedPath) {
		m.updateJob(jobID, func(job *Job) {
			job.State = StateExtracting
			job.Progress = 0
			job.StageDetail = "Inspecting ZIP & checking disk space"
			appendJobLog(job, "ZIP archive detected — checking uncompressed size and disk space")
		})

		info, err := extract.InspectZip(downloadedPath)
		if err != nil {
			m.failJob(jobID, "ZIP inspect failed: "+err.Error())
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
			m.failJob(jobID, "Extraction failed: "+err.Error())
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

	// Step 2: Automatic video & audio analysis + Intel QSV low-power re-encoding with VMAF check (per-job toggle).
	if jobAutoReencode {
		var videos []string
		for _, f := range candidateFiles {
			if media.IsVideoFile(f) {
				videos = append(videos, f)
			}
		}

		if len(videos) > 0 {
			m.mu.RLock()
			caps := m.caps
			m.mu.RUnlock()

			jobCfg := cfg
			jobCfg.ReencodeAudio = jobReencodeAudio

			for idx, vpath := range videos {
				if err := ctx.Err(); err != nil {
					m.failJob(jobID, "Cancelled during video processing")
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
					caps,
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
						// Update job file path if single video was replaced in-place (.mp4 -> .mkv).
						if report.Status == "encoded" && len(videos) == 1 {
							job.FilePath = report.OutputPath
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

	// Mark job completed!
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

func (m *Manager) cleanupCancel(jobID string) {
	m.mu.Lock()
	delete(m.cancels, jobID)
	m.mu.Unlock()
}

func (m *Manager) failJob(jobID, errMsg string) {
	m.updateJob(jobID, func(job *Job) {
		job.State = StateFailed
		job.Error = errMsg
		job.StageDetail = "Failed"
		appendJobLog(job, "ERROR: "+errMsg)
	})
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
		// Recover interrupted in-flight jobs cleanly.
		switch j.State {
		case StateDownloading:
			j.State = StateQueued
			j.SpeedBytesPerS = 0
			j.ETASeconds = 0
			j.StageDetail = "Resuming after restart"
		case StateExtracting, StateAnalyzing, StateEncoding, StateVerifying:
			j.State = StateFailed
			j.Error = "interrupted by restart; click retry to resume post-processing"
			j.StageDetail = "Interrupted"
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
