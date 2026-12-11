package queue

import (
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
	"downgoat/internal/media"
)

// JobState represents the lifecycle state of a download job.
type JobState string

const (
	StateQueued      JobState = "queued"
	StateDownloading JobState = "downloading"
	StatePaused      JobState = "paused"
	StateExtracting  JobState = "extracting"
	StateAnalyzing   JobState = "analyzing"
	StateEncoding    JobState = "encoding"
	StateVerifying   JobState = "verifying"
	StateCompleted   JobState = "completed"
	StateFailed      JobState = "failed"
)

// Job represents a single URL download and its post-processing pipeline.
type Job struct {
	ID              string                 `json:"id"`
	URL             string                 `json:"url"`
	Subdir          string                 `json:"subdir,omitempty"`
	Filename        string                 `json:"filename"`
	FilePath        string                 `json:"file_path,omitempty"`
	State           JobState               `json:"state"`
	StageDetail     string                 `json:"stage_detail,omitempty"`
	TotalBytes      int64                  `json:"total_bytes"`
	DownloadedBytes int64                  `json:"downloaded_bytes"`
	SpeedBytesPerS  int64                  `json:"speed_bytes_per_sec"`
	ETASeconds      int64                  `json:"eta_seconds"`
	Progress        float64                `json:"progress"` // 0..100 for current stage
	AutoExtract     bool                   `json:"auto_extract"`
	AutoReencode    bool                   `json:"auto_reencode"`
	ReencodeAudio   bool                   `json:"reencode_audio"`
	KeepOriginal    bool                   `json:"keep_original"`
	OutputSuffix    string                 `json:"output_suffix,omitempty"`
	ExtractedFiles  []string               `json:"extracted_files,omitempty"`
	MediaReports    []*media.ProcessReport `json:"media_reports,omitempty"`
	Logs            []string               `json:"logs,omitempty"`
	Error           string                 `json:"error,omitempty"`
	CreatedAt       time.Time              `json:"created_at"`
	UpdatedAt       time.Time              `json:"updated_at"`
	CompletedAt     *time.Time             `json:"completed_at,omitempty"`
}

// AddRequest defines parameters to enqueue one or more URLs.
type AddRequest struct {
	URLs          []string `json:"urls"`
	Subdir        string   `json:"subdir,omitempty"`
	AutoExtract   *bool    `json:"auto_extract,omitempty"`
	AutoReencode  *bool    `json:"auto_reencode,omitempty"`
	ReencodeAudio *bool    `json:"reencode_audio,omitempty"`
	KeepOriginal  *bool    `json:"keep_original,omitempty"`
	OutputSuffix  *string  `json:"output_suffix,omitempty"`
}

// JobOptionsUpdate updates per-job post-processing flags before post-processing begins.
type JobOptionsUpdate struct {
	AutoExtract   *bool   `json:"auto_extract,omitempty"`
	AutoReencode  *bool   `json:"auto_reencode,omitempty"`
	ReencodeAudio *bool   `json:"reencode_audio,omitempty"`
	KeepOriginal  *bool   `json:"keep_original,omitempty"`
	OutputSuffix  *string `json:"output_suffix,omitempty"`
}

// Snapshot is the complete live state sent to the Web UI and API clients.
type Snapshot struct {
	QueuePaused      bool               `json:"queue_paused"`
	TotalSpeedBytes  int64              `json:"total_speed_bytes"`
	RateLimitBytes   int64              `json:"rate_limit_bytes"`
	ActiveDownloads  int                `json:"active_downloads"`
	ActivePostProc   int                `json:"active_postproc"`
	DiskUsage        disk.Usage         `json:"disk_usage"`
	Capabilities     media.Capabilities `json:"capabilities"`
	Config           config.Config      `json:"config"`
	Jobs             []*Job             `json:"jobs"`
	Timestamp        time.Time          `json:"timestamp"`
}
