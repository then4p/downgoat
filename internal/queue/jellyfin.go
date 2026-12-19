package queue

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
	"downgoat/internal/jellyfin"
	"downgoat/internal/media"
)

// JellyfinStatus is the stage of a job's copy into the Jellyfin library. It is
// independent of JobState, so a rip can encode while its title is still unknown.
type JellyfinStatus string

const (
	JellyfinLookup  JellyfinStatus = "lookup"  // identifying the title online
	JellyfinTodo    JellyfinStatus = "todo"    // waiting for the user
	JellyfinReady   JellyfinStatus = "ready"   // identified, copies when the job finishes
	JellyfinCopying JellyfinStatus = "copying" // copying into the library
	JellyfinDone    JellyfinStatus = "done"
)

// JellyfinTask tracks the copy of one job into the Jellyfin library.
type JellyfinTask struct {
	Status     JellyfinStatus   `json:"status"`
	MediaType  string           `json:"media_type"` // "movie" or "tv"
	Title      string           `json:"title"`
	Year       int              `json:"year,omitempty"`
	IMDbID     string           `json:"imdb_id,omitempty"`
	Season     int              `json:"season,omitempty"`
	Episode    int              `json:"episode,omitempty"`
	Candidates []jellyfin.Match `json:"candidates,omitempty"`
	Message    string           `json:"message,omitempty"`
	DestPath   string           `json:"dest_path,omitempty"`
	DestBytes  int64            `json:"dest_bytes,omitempty"` // size of the finished copy
	RipDeleted bool             `json:"rip_deleted,omitempty"`
	Progress   float64          `json:"progress"`
	Copied     int64            `json:"copied_bytes,omitempty"`
	Total      int64            `json:"total_bytes,omitempty"`
	Speed      int64            `json:"speed_bytes_per_sec,omitempty"`
	ETASeconds int64            `json:"eta_seconds,omitempty"`
	Force      bool             `json:"force,omitempty"` // copy although the re-encode failed
}

// JellyfinRequest identifies a rip by hand, or starts an online lookup for it.
type JellyfinRequest struct {
	Lookup    bool   `json:"lookup,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Title     string `json:"title,omitempty"`
	Year      int    `json:"year,omitempty"`
	IMDbID    string `json:"imdb_id,omitempty"`
	Season    int    `json:"season,omitempty"`
	Episode   int    `json:"episode,omitempty"`
}

func (defaultDiscRunner) IdentifyTitle(ctx context.Context, omdbKey, name string, runtimeSec int) (jellyfin.Result, error) {
	return jellyfin.NewClient(omdbKey).Identify(ctx, name, runtimeSec)
}

func jellyfinKey(id string) string { return "jellyfin:" + id }

func jellyfinRoot(cfg config.Config, mediaType string) (string, error) {
	root, label := cfg.JellyfinMoviesDir, "movies"
	if mediaType == jellyfin.MediaTV {
		root, label = cfg.JellyfinTVDir, "TV shows"
	}
	if root == "" {
		return "", fmt.Errorf("no Jellyfin %s folder is set in Settings", label)
	}
	return root, nil
}

func (j *Job) jellyfinSource() string {
	if j.OutputPath != "" {
		return j.OutputPath
	}
	if j.RippedPath != "" {
		return j.RippedPath
	}
	if j.FilePath != "" && media.IsVideoFile(j.FilePath) {
		return j.FilePath
	}
	// For extracted ZIP archives, pick the largest extracted video file.
	var best string
	var bestSize int64 = -1
	for _, f := range j.ExtractedFiles {
		if !media.IsVideoFile(f) {
			continue
		}
		if st, err := os.Stat(f); err == nil && st.Size() > bestSize {
			best = f
			bestSize = st.Size()
		} else if best == "" {
			best = f
		}
	}
	return best
}

func (t *JellyfinTask) item() jellyfin.Item {
	return jellyfin.Item{MediaType: t.MediaType, Title: t.Title, Year: t.Year, IMDbID: t.IMDbID, Season: t.Season, Episode: t.Episode}
}

// SubmitJellyfin queues a finished rip/job for copying into the Jellyfin library.
func (m *Manager) SubmitJellyfin(id string, req JellyfinRequest) (*Job, error) {
	cfg := m.cfgStore.Get()

	m.mu.RLock()
	j, ok := m.jobMap[id]
	var src string
	if ok {
		src = j.jellyfinSource()
	}
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("job %s not found", id)
	}
	if src == "" {
		return nil, fmt.Errorf("job has no video file yet")
	}
	if _, err := os.Stat(src); err != nil {
		return nil, fmt.Errorf("video file not found: %s", src)
	}

	task := &JellyfinTask{Status: JellyfinLookup, MediaType: jellyfin.MediaMovie}
	if req.Lookup {
		if !cfg.JellyfinEnabled() {
			return nil, fmt.Errorf("no Jellyfin folder is set in Settings")
		}
	} else {
		item := jellyfin.Item{MediaType: req.MediaType, Title: req.Title, Year: req.Year, IMDbID: req.IMDbID, Season: req.Season, Episode: req.Episode}
		if err := item.Validate(); err != nil {
			return nil, err
		}
		root, err := jellyfinRoot(cfg, item.MediaType)
		if err != nil {
			return nil, err
		}
		if _, err := jellyfin.Destination(root, item, filepath.Ext(src)); err != nil {
			return nil, err
		}
		task = &JellyfinTask{
			Status: JellyfinReady, MediaType: item.MediaType, Title: item.Title, Year: item.Year,
			IMDbID: item.IMDbID, Season: item.Season, Episode: item.Episode,
		}
	}

	m.mu.Lock()
	j, ok = m.jobMap[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("job %s not found", id)
	}
	if t := j.Jellyfin; t != nil {
		if t.Status == JellyfinCopying || t.Status == JellyfinDone || (req.Lookup && t.Status == JellyfinLookup) {
			m.mu.Unlock()
			return nil, fmt.Errorf("the Jellyfin copy is already %s", t.Status)
		}
		task.Candidates = t.Candidates
	}
	if cancel, ok := m.cancels[jellyfinKey(id)]; ok {
		cancel()
	}
	task.Force = j.State == StateFailed
	j.Jellyfin = task
	j.UpdatedAt = time.Now()
	if !req.Lookup {
		appendJobLog(j, fmt.Sprintf("Jellyfin: identified by user as %s", describeItem(task.item())))
	}
	_ = m.saveStateLocked()
	cp := cloneJob(j)
	m.mu.Unlock()

	m.wakeScheduler()
	m.notifySubscribers()
	return cp, nil
}

// scheduleJellyfinLocked starts pending lookups and at most one copy.
func (m *Manager) scheduleJellyfinLocked() {
	for i := len(m.jobs) - 1; i >= 0; i-- {
		j := m.jobs[i]
		t := j.Jellyfin
		if t == nil {
			continue
		}
		key := jellyfinKey(j.ID)
		if _, busy := m.cancels[key]; busy {
			continue
		}
		switch {
		case t.Status == JellyfinLookup:
			ctx, cancel := context.WithCancel(m.rootCtx)
			m.cancels[key] = cancel
			m.wg.Add(1)
			go m.runJellyfinLookup(ctx, j.ID, t)
		case t.Status == JellyfinReady && !m.activeCopy &&
			(j.State == StateCompleted || (j.State == StateFailed && t.Force)):
			ctx, cancel := context.WithCancel(m.rootCtx)
			m.cancels[key] = cancel
			m.activeCopy = true
			t.Status = JellyfinCopying
			t.Progress, t.Copied, t.Total, t.Speed, t.ETASeconds = 0, 0, 0, 0, 0
			t.Message = ""
			m.wg.Add(1)
			go m.runJellyfinCopy(ctx, j.ID, t)
		}
	}
}

func (m *Manager) withJellyfinTask(id string, task *JellyfinTask, fn func(*Job)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobMap[id]; ok && j.Jellyfin == task {
		fn(j)
		j.UpdatedAt = time.Now()
	}
}

func (m *Manager) finishJellyfinStep(id string, copying bool) {
	m.mu.Lock()
	if cancel, ok := m.cancels[jellyfinKey(id)]; ok {
		cancel()
		delete(m.cancels, jellyfinKey(id))
	}
	if copying {
		m.activeCopy = false
	}
	_ = m.saveStateLocked()
	m.mu.Unlock()
	m.wakeScheduler()
	m.notifySubscribers()
	m.wg.Done()
}

func (m *Manager) runJellyfinLookup(ctx context.Context, id string, task *JellyfinTask) {
	defer m.finishJellyfinStep(id, false)
	m.notifySubscribers()

	var name string
	var runtime int
	m.withJellyfinTask(id, task, func(j *Job) {
		name = j.MovieName
		if name == "" {
			src := j.jellyfinSource()
			if src != "" {
				base := filepath.Base(src)
				name = strings.TrimSuffix(base, filepath.Ext(base))
			} else {
				name = strings.TrimSuffix(j.Filename, filepath.Ext(j.Filename))
			}
		}
		if j.SelectedTitle != nil {
			runtime = j.SelectedTitle.DurationSec
		}
	})
	cfg := m.cfgStore.Get()
	res, err := m.discRunner.IdentifyTitle(ctx, cfg.OMDbAPIKey, name, runtime)
	if m.rootCtx.Err() != nil {
		return
	}

	m.withJellyfinTask(id, task, func(j *Job) {
		task.Status = JellyfinTodo
		task.Title, task.Year = res.Title, res.Year
		task.Season, task.Episode = res.Season, res.Episode
		task.Candidates = res.Candidates
		task.Message = res.Message
		if res.MediaType != "" {
			task.MediaType = res.MediaType
		}
		if task.Title == "" {
			task.Title = name
		}
		if err != nil {
			task.Message = err.Error()
		} else if res.Match != nil {
			task.Title, task.Year, task.IMDbID = res.Match.Title, res.Match.Year, res.Match.IMDbID
			item := task.item()
			if verr := item.Validate(); verr != nil {
				task.Message = verr.Error()
			} else {
				task.Status = JellyfinReady
				appendJobLog(j, "Jellyfin: matched "+describeItem(item))
				return
			}
		}
		appendJobLog(j, "Jellyfin: needs your input — "+task.Message)
	})
}

func (m *Manager) runJellyfinCopy(ctx context.Context, id string, task *JellyfinTask) {
	defer m.finishJellyfinStep(id, true)
	m.notifySubscribers()

	var src string
	var item jellyfin.Item
	m.withJellyfinTask(id, task, func(j *Job) { src, item = j.jellyfinSource(), task.item() })
	if src == "" {
		return
	}

	dest, size, err := m.copyToJellyfin(ctx, id, task, src, item)
	if m.rootCtx.Err() != nil && err != nil {
		return
	}
	m.withJellyfinTask(id, task, func(j *Job) {
		task.Speed, task.ETASeconds = 0, 0
		if err != nil {
			task.Status = JellyfinTodo
			task.Message = "Copy failed: " + err.Error()
			if errors.Is(err, context.Canceled) {
				task.Message = "Copy canceled"
			} else if errors.Is(err, jellyfin.ErrExists) {
				task.Message = err.Error()
			}
			appendJobLog(j, "Jellyfin: "+task.Message)
			return
		}
		task.Status = JellyfinDone
		task.Progress = 100
		task.DestPath = dest
		task.DestBytes = size
		task.Candidates = nil
		appendJobLog(j, "Jellyfin: copied to "+dest)
	})
}

func (m *Manager) copyToJellyfin(ctx context.Context, id string, task *JellyfinTask, src string, item jellyfin.Item) (string, int64, error) {
	cfg := m.cfgStore.Get()
	root, err := jellyfinRoot(cfg, item.MediaType)
	if err != nil {
		return "", 0, err
	}
	st, err := os.Stat(src)
	if err != nil {
		return "", 0, err
	}
	dest, err := jellyfin.Destination(root, item, strings.ToLower(filepath.Ext(src)))
	if err != nil {
		return "", 0, err
	}
	if _, err := disk.CheckSpace(root, uint64(st.Size()), uint64(cfg.MinFreeSpaceMB)*1024*1024); err != nil {
		return "", 0, err
	}
	m.appendLog(id, "Jellyfin: copying to "+dest)
	meter := newSpeedMeter(time.Now())
	err = jellyfin.Copy(ctx, src, dest, func(copied, total int64) {
		m.withJellyfinTask(id, task, func(*Job) {
			task.Copied, task.Total = copied, total
			if total > 0 {
				task.Progress = 100 * float64(copied) / float64(total)
			}
			task.Speed = meter.update(time.Now(), copied)
			task.ETASeconds = 0
			if task.Speed > 0 {
				task.ETASeconds = (total - copied + task.Speed - 1) / task.Speed
			}
		})
	})
	return dest, st.Size(), err
}

// DeleteRip deletes a job's ripped files once its Jellyfin copy is verified. The job
// stays in the list.
func (m *Manager) DeleteRip(id string) (*Job, error) {
	cfg := m.cfgStore.Get()
	ripDir, err := filepath.Abs(cfg.EffectiveRipDir())
	if err != nil {
		return nil, err
	}
	dlDir, _ := filepath.Abs(cfg.DownloadDir)

	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobMap[id]
	if !ok {
		return nil, fmt.Errorf("job %s not found", id)
	}
	t := j.Jellyfin
	if t == nil || t.Status != JellyfinDone {
		return nil, fmt.Errorf("this rip has not been copied to Jellyfin yet")
	}
	if t.RipDeleted {
		return nil, fmt.Errorf("the rip is already deleted")
	}
	if j.State != StateCompleted && j.State != StateFailed {
		return nil, fmt.Errorf("job is currently %s", j.State)
	}
	copied, err := os.Stat(t.DestPath)
	if err != nil || !copied.Mode().IsRegular() || copied.Size() != t.DestBytes {
		return nil, fmt.Errorf("kept the rip: the Jellyfin copy is missing or incomplete (%s)", t.DestPath)
	}

	candidates := []string{j.RippedPath, j.OutputPath, j.jellyfinSource()}
	if j.FilePath != "" && media.IsVideoFile(j.FilePath) {
		candidates = append(candidates, j.FilePath)
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		inRip := strings.HasPrefix(abs, ripDir+string(filepath.Separator))
		inDL := dlDir != "" && strings.HasPrefix(abs, dlDir+string(filepath.Separator))
		if !inRip && !inDL {
			return nil, fmt.Errorf("kept the local file: %s is outside the download/rip folder", p)
		}
		if st, err := os.Stat(abs); err == nil && os.SameFile(st, copied) {
			return nil, fmt.Errorf("kept the local file: it is the same file as the Jellyfin copy")
		}
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if dir := filepath.Dir(abs); dir != ripDir && dir != dlDir {
			_ = os.Remove(dir) // only succeeds when empty
		}
	}
	j.RippedPath, j.OutputPath, j.FilePath = "", "", ""
	t.RipDeleted = true
	j.UpdatedAt = time.Now()
	appendJobLog(j, "Deleted local file; the Jellyfin copy remains")
	_ = m.saveStateLocked()
	m.notifySubscribers()
	return cloneJob(j), nil
}

func describeItem(it jellyfin.Item) string {
	s := fmt.Sprintf("%s (%d)", it.Title, it.Year)
	if it.MediaType == jellyfin.MediaTV {
		s += fmt.Sprintf(" S%02dE%02d", it.Season, it.Episode)
	}
	return s
}

// speedMeter smooths a byte counter into a readable rate.
type speedMeter struct {
	at    time.Time
	bytes int64
	rate  float64
}

func newSpeedMeter(now time.Time) *speedMeter { return &speedMeter{at: now} }

func (s *speedMeter) update(now time.Time, total int64) int64 {
	dt := now.Sub(s.at).Seconds()
	if dt >= 1 {
		current := float64(total-s.bytes) / dt
		if s.rate == 0 {
			s.rate = current
		} else {
			weight := 1 - math.Exp(-dt/8)
			s.rate += weight * (current - s.rate)
		}
		s.at, s.bytes = now, total
	}
	return int64(s.rate)
}
