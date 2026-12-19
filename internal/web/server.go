package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"downgoat/internal/config"
	"downgoat/internal/jellyfin"
	"downgoat/internal/queue"
)

//go:embed static/*
var staticFS embed.FS

// Server serves the unified Web UI, REST API, and SSE stream for downloads and disc rips.
type Server struct {
	mgr *queue.Manager
	mux *http.ServeMux
}

// NewServer creates an HTTP handler wired to the queue manager.
func NewServer(mgr *queue.Manager) (*Server, error) {
	s := &Server{
		mgr: mgr,
		mux: http.NewServeMux(),
	}

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	fileServer := http.FileServer(http.FS(sub))

	// Core & SSE
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/snapshot", s.handleSnapshot)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)

	// Downloads & queue
	s.mux.HandleFunc("POST /api/jobs", s.handleAddJobs)
	s.mux.HandleFunc("POST /api/jobs/reorder", s.handleReorderJobs)
	s.mux.HandleFunc("POST /api/jobs/clear-completed", s.handleClearCompleted)
	s.mux.HandleFunc("POST /api/jobs/{id}/pause", s.handlePauseJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/resume", s.handleResumeJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/retry", s.handleRetryJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/cancel", s.handleCancelJob)
	s.mux.HandleFunc("PATCH /api/jobs/{id}/options", s.handleUpdateJobOptions)
	s.mux.HandleFunc("POST /api/jobs/{id}/select-title", s.handleSelectTitle)
	s.mux.HandleFunc("POST /api/jobs/{id}/reencode", s.handleReencodeJob)
	s.mux.HandleFunc("POST /api/jobs/{id}/jellyfin", s.handleJellyfin)
	s.mux.HandleFunc("POST /api/jobs/{id}/delete-rip", s.handleDeleteRip)
	s.mux.HandleFunc("DELETE /api/jobs/{id}", s.handleDeleteJob)

	// Global queue & rate limit
	s.mux.HandleFunc("POST /api/queue/pause", s.handleQueuePause)
	s.mux.HandleFunc("PUT /api/ratelimit", s.handleRateLimit)

	// Optical drive & auto-rip watcher
	s.mux.HandleFunc("POST /api/drive/rip", s.handleTriggerRip)
	s.mux.HandleFunc("POST /api/drive/eject", s.handleEject)
	s.mux.HandleFunc("POST /api/watch/pause", s.handleWatchPause)

	// Config
	s.mux.HandleFunc("GET /api/config", s.handleGetConfig)
	s.mux.HandleFunc("PUT /api/config", s.handleUpdateConfig)
	s.mux.HandleFunc("POST /api/omdb/verify", s.handleVerifyOMDb)

	s.mux.Handle("/", fileServer)

	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	snap := s.mgr.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"capabilities": snap.Capabilities,
		"drive":        snap.Drive,
	})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Snapshot())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.mgr.Subscribe()
	defer unsub()

	sendSnapshot := func() bool {
		data, err := json.Marshal(s.mgr.Snapshot())
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !sendSnapshot() {
		return
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if !sendSnapshot() {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleAddJobs(w http.ResponseWriter, r *http.Request) {
	var req queue.AddRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	jobs, err := s.mgr.AddURLs(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"jobs": jobs})
}

func (s *Server) handleTriggerRip(w http.ResponseWriter, r *http.Request) {
	var req queue.RipRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && err != io.EOF {
			writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
	}
	job, err := s.mgr.TriggerRip(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"job": job})
}

func (s *Server) handleEject(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.EjectDrive(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWatchPause(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	s.mgr.SetWatchPaused(body.Paused)
	writeJSON(w, http.StatusOK, map[string]any{"watch_paused": body.Paused})
}

func (s *Server) handleReorderJobs(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if err := s.mgr.ReorderJobs(body.IDs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleClearCompleted(w http.ResponseWriter, r *http.Request) {
	n := s.mgr.ClearCompleted()
	writeJSON(w, http.StatusOK, map[string]any{"removed": n})
}

func (s *Server) handlePauseJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.PauseJob(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleResumeJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.ResumeJob(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRetryJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.mgr.RetryJob(id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.mgr.CancelJob(id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUpdateJobOptions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var upd queue.JobOptionsUpdate
	if err := json.NewDecoder(r.Body).Decode(&upd); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	job, err := s.mgr.UpdateJobOptions(id, upd)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleSelectTitle(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req queue.SelectTitleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	job, err := s.mgr.SelectTitle(id, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleReencodeJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, err := s.mgr.ReencodeJob(id)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleJellyfin(w http.ResponseWriter, r *http.Request) {
	var req queue.JellyfinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	job, err := s.mgr.SubmitJellyfin(r.PathValue("id"), req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteRip(w http.ResponseWriter, r *http.Request) {
	job, err := s.mgr.DeleteRip(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	deleteFiles := strings.EqualFold(r.URL.Query().Get("delete_files"), "true")
	if err := s.mgr.DeleteJob(id, deleteFiles); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleQueuePause(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	s.mgr.SetQueuePaused(body.Paused)
	writeJSON(w, http.StatusOK, map[string]any{"queue_paused": body.Paused})
}

func (s *Server) handleRateLimit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BytesPerSec int64 `json:"bytes_per_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	cfg, err := s.mgr.SetRateLimit(body.BytesPerSec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rate_limit_bytes_per_sec": cfg.RateLimitBytesPerSec})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.Snapshot().Config)
}

func (s *Server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var patch struct {
		MaxConcurrentDownloads *int     `json:"max_concurrent_downloads"`
		MaxConcurrentEncodes   *int     `json:"max_concurrent_encodes"`
		RateLimitBytesPerSec   *int64   `json:"rate_limit_bytes_per_sec"`
		AutoExtract            *bool    `json:"auto_extract"`
		DeleteArchiveOnExtract *bool    `json:"delete_archive_on_extract"`
		MinFreeSpaceMB         *int64   `json:"min_free_space_mb"`
		AutoReencode           *bool    `json:"auto_reencode"`
		ReencodeAudio          *bool    `json:"reencode_audio"`
		KeepOriginal           *bool    `json:"keep_original"`
		OutputSuffix           *string  `json:"output_suffix"`
		VMAFTarget             *float64 `json:"vmaf_target"`
		VMAFSubsample          *int     `json:"vmaf_subsample"`
		QSVInitialQ            *int     `json:"qsv_initial_q"`
		QSVPreset              *string  `json:"qsv_preset"`
		MinSavingsPercent      *float64 `json:"min_savings_percent"`

		Device            *string `json:"device"`
		PollIntervalSec   *int    `json:"poll_interval_sec"`
		AutoRip           *bool   `json:"auto_rip"`
		PickTitle         *bool   `json:"pick_title"`
		AutoEject         *bool   `json:"auto_eject"`
		CreateMovieSubdir *bool   `json:"create_movie_subdir"`
		MinTitleLengthSec *int    `json:"min_title_length_sec"`
		MakeMKVKey        *string `json:"makemkv_key"`
		JellyfinMoviesDir *string `json:"jellyfin_movies_dir"`
		JellyfinTVDir     *string `json:"jellyfin_tv_dir"`
		JellyfinAutoCopy  *bool   `json:"jellyfin_auto_copy"`
		OMDbAPIKey        *string `json:"omdb_api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}

	updated, err := s.mgr.UpdateConfig(func(c *config.Config) {
		if patch.MaxConcurrentDownloads != nil {
			c.MaxConcurrentDownloads = *patch.MaxConcurrentDownloads
		}
		if patch.MaxConcurrentEncodes != nil {
			c.MaxConcurrentEncodes = *patch.MaxConcurrentEncodes
		}
		if patch.RateLimitBytesPerSec != nil {
			c.RateLimitBytesPerSec = *patch.RateLimitBytesPerSec
		}
		if patch.AutoExtract != nil {
			c.AutoExtract = *patch.AutoExtract
		}
		if patch.DeleteArchiveOnExtract != nil {
			c.DeleteArchiveOnExtract = *patch.DeleteArchiveOnExtract
		}
		if patch.MinFreeSpaceMB != nil {
			c.MinFreeSpaceMB = *patch.MinFreeSpaceMB
		}
		if patch.AutoReencode != nil {
			c.AutoReencode = *patch.AutoReencode
		}
		if patch.ReencodeAudio != nil {
			c.ReencodeAudio = *patch.ReencodeAudio
		}
		if patch.KeepOriginal != nil {
			c.KeepOriginal = *patch.KeepOriginal
		}
		if patch.OutputSuffix != nil {
			c.OutputSuffix = *patch.OutputSuffix
		}
		if patch.VMAFTarget != nil {
			c.VMAFTarget = *patch.VMAFTarget
		}
		if patch.VMAFSubsample != nil {
			c.VMAFSubsample = *patch.VMAFSubsample
		}
		if patch.QSVInitialQ != nil {
			c.QSVInitialQ = *patch.QSVInitialQ
		}
		if patch.QSVPreset != nil {
			c.QSVPreset = *patch.QSVPreset
		}
		if patch.MinSavingsPercent != nil {
			c.MinSavingsPercent = *patch.MinSavingsPercent
		}
		if patch.Device != nil {
			c.Device = *patch.Device
		}
		if patch.PollIntervalSec != nil {
			c.PollIntervalSec = *patch.PollIntervalSec
		}
		if patch.AutoRip != nil {
			c.AutoRip = *patch.AutoRip
		}
		if patch.PickTitle != nil {
			c.PickTitle = *patch.PickTitle
		}
		if patch.AutoEject != nil {
			c.AutoEject = *patch.AutoEject
		}
		if patch.CreateMovieSubdir != nil {
			c.CreateMovieSubdir = *patch.CreateMovieSubdir
		}
		if patch.MinTitleLengthSec != nil {
			c.MinTitleLengthSec = *patch.MinTitleLengthSec
		}
		if patch.MakeMKVKey != nil {
			c.MakeMKVKey = *patch.MakeMKVKey
		}
		if patch.JellyfinMoviesDir != nil {
			c.JellyfinMoviesDir = *patch.JellyfinMoviesDir
		}
		if patch.JellyfinTVDir != nil {
			c.JellyfinTVDir = *patch.JellyfinTVDir
		}
		if patch.JellyfinAutoCopy != nil {
			c.JellyfinAutoCopy = *patch.JellyfinAutoCopy
		}
		if patch.OMDbAPIKey != nil {
			c.OMDbAPIKey = *patch.OMDbAPIKey
		}
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleVerifyOMDb(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APIKey string `json:"api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	key := strings.TrimSpace(body.APIKey)
	if key == "" {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": "OMDb API key is empty"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if err := jellyfin.NewClient(key).VerifyOMDbKey(ctx); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
