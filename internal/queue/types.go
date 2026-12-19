package queue

import (
	"time"

	"downgoat/internal/config"
	"downgoat/internal/disk"
	"downgoat/internal/drive"
	"downgoat/internal/makemkv"
	"downgoat/internal/media"
)

// JobType distinguishes HTTP URL downloads from optical disc rips.
type JobType string

const (
	JobTypeDownload JobType = "download"
	JobTypeDisc     JobType = "disc"
)

// JobState represents the lifecycle state of a download or disc rip job.
type JobState string

const (
	StateQueued            JobState = "queued"
	StateDownloading       JobState = "downloading"
	StatePaused            JobState = "paused"
	StateExtracting        JobState = "extracting"
	StateScanning          JobState = "scanning"
	StateAwaitingSelection JobState = "awaiting_selection"
	StateRipping           JobState = "ripping"
	StateEncodeQueued      JobState = "encode_queued"
	StateAnalyzing         JobState = "analyzing"
	StateEncoding          JobState = "encoding"
	StateVerifying         JobState = "verifying"
	StateCompleted         JobState = "completed"
	StateFailed            JobState = "failed"
)

// Capabilities reports availability of media (ffmpeg/QSV/VMAF) and optical disc tools.
type Capabilities struct {
	media.Capabilities
	MakeMKVAvailable bool   `json:"makemkv_available"`
	MakeMKVDetail    string `json:"makemkv_detail,omitempty"`
	EjectAvailable   bool   `json:"eject_available"`
}

// Job represents a single URL download or optical disc rip and its post-processing pipeline.
type Job struct {
	ID              string                 `json:"id"`
	Type            JobType                `json:"type"` // "download" (default) or "disc"
	URL             string                 `json:"url,omitempty"`
	Subdir          string                 `json:"subdir,omitempty"`
	Filename        string                 `json:"filename"`
	FilePath        string                 `json:"file_path,omitempty"`
	State           JobState               `json:"state"`
	StageDetail     string                 `json:"stage_detail,omitempty"`
	TotalBytes      int64                  `json:"total_bytes"`
	DownloadedBytes int64                  `json:"downloaded_bytes"`
	WrittenBytes    int64                  `json:"written_bytes,omitempty"`
	SpeedBytesPerS  int64                  `json:"speed_bytes_per_sec"`
	ETASeconds      int64                  `json:"eta_seconds"`
	Progress        float64                `json:"progress"` // 0..100 for current stage
	AutoExtract     bool                   `json:"auto_extract,omitempty"`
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

	// Optical disc rip & Jellyfin fields.
	Device          string              `json:"device,omitempty"`
	DiscFingerprint string              `json:"disc_fingerprint,omitempty"`
	DiscLabel       string              `json:"disc_label,omitempty"`
	DiscType        string              `json:"disc_type,omitempty"`
	MovieName       string              `json:"movie_name,omitempty"`
	CustomName      string              `json:"custom_name,omitempty"`
	RequestedTitle  *int                `json:"requested_title,omitempty"` // nil = auto-select main movie
	PickTitle       bool                `json:"pick_title,omitempty"`      // pause after scan for user title selection
	Scanned         bool                `json:"scanned,omitempty"`         // true once MakeMKV scan has completed
	ScanMinLength   int                 `json:"scan_min_length,omitempty"` // minlength used during scan
	Titles          []makemkv.TitleInfo `json:"titles,omitempty"`
	SelectedTitle   *makemkv.TitleInfo  `json:"selected_title,omitempty"`
	SelectionReason string              `json:"selection_reason,omitempty"`
	RippedPath      string              `json:"ripped_path,omitempty"`
	OutputPath      string              `json:"output_path,omitempty"`
	AutoEject       bool                `json:"auto_eject,omitempty"`
	Jellyfin        *JellyfinTask       `json:"jellyfin,omitempty"`
	TriggeredBy     string              `json:"triggered_by,omitempty"` // "auto" or "manual"
}

// IsDisc reports whether this job is an optical disc rip job.
func (j *Job) IsDisc() bool {
	return j.Type == JobTypeDisc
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

// RipRequest defines parameters to manually trigger a disc rip.
type RipRequest struct {
	MovieName     string  `json:"movie_name,omitempty"`
	TitleID       *int    `json:"title_id,omitempty"`
	PickTitle     *bool   `json:"pick_title,omitempty"`
	AutoEject     *bool   `json:"auto_eject,omitempty"`
	AutoReencode  *bool   `json:"auto_reencode,omitempty"`
	ReencodeAudio *bool   `json:"reencode_audio,omitempty"`
	KeepOriginal  *bool   `json:"keep_original,omitempty"`
	OutputSuffix  *string `json:"output_suffix,omitempty"`
}

// SelectTitleRequest confirms which scanned title to rip for a job in awaiting_selection.
type SelectTitleRequest struct {
	TitleID   int    `json:"title_id"`
	MovieName string `json:"movie_name,omitempty"`
}

// JobOptionsUpdate updates per-job post-download/post-rip flags before the relevant stage begins.
type JobOptionsUpdate struct {
	AutoExtract   *bool   `json:"auto_extract,omitempty"`
	PickTitle     *bool   `json:"pick_title,omitempty"`
	AutoEject     *bool   `json:"auto_eject,omitempty"`
	AutoReencode  *bool   `json:"auto_reencode,omitempty"`
	ReencodeAudio *bool   `json:"reencode_audio,omitempty"`
	KeepOriginal  *bool   `json:"keep_original,omitempty"`
	OutputSuffix  *string `json:"output_suffix,omitempty"`
}

// Snapshot is the complete live state sent to the Web UI and API clients.
type Snapshot struct {
	QueuePaused     bool          `json:"queue_paused"`
	WatchPaused     bool          `json:"watch_paused"`
	TotalSpeedBytes int64         `json:"total_speed_bytes"`
	RateLimitBytes  int64         `json:"rate_limit_bytes"`
	ActiveDownloads int           `json:"active_downloads"`
	ActiveRip       bool          `json:"active_rip"`
	ActivePostProc  int           `json:"active_postproc"`
	ActiveEncodes   int           `json:"active_encodes"`
	Drive           drive.Status  `json:"drive"`
	DiskUsage       disk.Usage    `json:"disk_usage"`
	RipDiskUsage    disk.Usage    `json:"rip_disk_usage"`
	Capabilities    Capabilities  `json:"capabilities"`
	Config          config.Config `json:"config"`
	Jobs            []*Job        `json:"jobs"`
	Timestamp       time.Time     `json:"timestamp"`
}
