package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Config holds runtime configuration for downgoat (downloads, optical disc ripping, encoding, and Jellyfin).
type Config struct {
	ListenAddr             string  `json:"listen_addr"`
	DownloadDir            string  `json:"download_dir"`
	RipDir                 string  `json:"rip_dir,omitempty"` // optional separate dir for disc rips (defaults to download_dir)
	StateDir               string  `json:"state_dir"`
	MaxConcurrentDownloads int     `json:"max_concurrent_downloads"`
	MaxConcurrentEncodes   int     `json:"max_concurrent_encodes"`
	RateLimitBytesPerSec   int64   `json:"rate_limit_bytes_per_sec"` // 0 = unlimited
	AutoExtract            bool    `json:"auto_extract"`
	DeleteArchiveOnExtract bool    `json:"delete_archive_on_extract"`
	MinFreeSpaceMB         int64   `json:"min_free_space_mb"`
	AutoReencode           bool    `json:"auto_reencode"`
	ReencodeAudio          bool    `json:"reencode_audio"` // false (default) = copy audio streams verbatim for TV/Jellyfin compatibility
	KeepOriginal           bool    `json:"keep_original"`  // false (default) = replace original in-place
	OutputSuffix           string  `json:"output_suffix"`  // suffix when keep_original is true (default "_encoded")
	VMAFTarget             float64 `json:"vmaf_target"`
	VMAFSubsample          int     `json:"vmaf_subsample"` // 0 = auto based on duration
	QSVInitialQ            int     `json:"qsv_initial_q"`
	QSVMinQ                int     `json:"qsv_min_q"`
	QSVMaxQ                int     `json:"qsv_max_q"`
	QSVPreset              string  `json:"qsv_preset"`
	MinSavingsPercent      float64 `json:"min_savings_percent"`
	FFmpegBin              string  `json:"ffmpeg_bin"`
	FFprobeBin             string  `json:"ffprobe_bin"`

	// Optical disc ripping (MakeMKV) & Jellyfin integration.
	Device            string `json:"device"`                 // "auto" or explicit path like "/dev/sr0"
	PollIntervalSec   int    `json:"poll_interval_sec"`      // optical drive polling interval in seconds
	AutoRip           bool   `json:"auto_rip"`               // automatically start ripping when a disc is inserted
	PickTitle         bool   `json:"pick_title"`             // pause after MakeMKV scan so the user can pick which title to rip
	AutoEject         bool   `json:"auto_eject"`             // automatically eject disc after ripping completes
	CreateMovieSubdir bool   `json:"create_movie_subdir"`    // save each rip inside <rip_dir>/<Movie_Title>/<Movie_Title>.mkv
	MinTitleLengthSec int    `json:"min_title_length_sec"`   // minimum title length (seconds) for main movie selection
	MakeMKVBin        string `json:"makemkv_bin"`            // path to makemkvcon binary
	MakeMKVKey        string `json:"makemkv_key,omitempty"`  // optional MakeMKV beta/license key written to ~/.MakeMKV/settings.conf
	EjectBin          string `json:"eject_bin"`              // path to eject binary
	JellyfinMoviesDir string `json:"jellyfin_movies_dir"`    // Jellyfin movies library folder (empty = off)
	JellyfinTVDir     string `json:"jellyfin_tv_dir"`        // Jellyfin TV shows library folder (empty = off)
	JellyfinAutoCopy  bool   `json:"jellyfin_auto_copy"`     // identify and copy finished rips automatically
	OMDbAPIKey        string `json:"omdb_api_key,omitempty"` // optional; IMDb title suggestions are used without it
}

// EffectiveRipDir returns RipDir if configured, otherwise DownloadDir.
func (c Config) EffectiveRipDir() string {
	if strings.TrimSpace(c.RipDir) != "" {
		return c.RipDir
	}
	return c.DownloadDir
}

// JellyfinEnabled reports whether at least one library folder is set.
func (c Config) JellyfinEnabled() bool {
	return c.JellyfinMoviesDir != "" || c.JellyfinTVDir != ""
}

// Default returns sensible defaults.
func Default() Config {
	return Config{
		ListenAddr:             ":8080",
		DownloadDir:            "./downloads",
		StateDir:               "./data",
		MaxConcurrentDownloads: 2,
		MaxConcurrentEncodes:   1,
		RateLimitBytesPerSec:   0,
		AutoExtract:            true,
		DeleteArchiveOnExtract: true,
		MinFreeSpaceMB:         512,
		AutoReencode:           true,
		ReencodeAudio:          false,
		KeepOriginal:           false,
		OutputSuffix:           "_encoded",
		VMAFTarget:             93.0,
		VMAFSubsample:          0,
		QSVInitialQ:            20,
		QSVMinQ:                14,
		QSVMaxQ:                34,
		QSVPreset:              "medium",
		MinSavingsPercent:      25.0,
		FFmpegBin:              "ffmpeg",
		FFprobeBin:             "ffprobe",
		Device:                 "auto",
		PollIntervalSec:        3,
		AutoRip:                true,
		PickTitle:              false,
		AutoEject:              true,
		CreateMovieSubdir:      true,
		MinTitleLengthSec:      1200,
		MakeMKVBin:             "makemkvcon",
		EjectBin:               "eject",
		JellyfinAutoCopy:       true,
	}
}

// ApplyEnv overrides config fields from DOWNGOAT_* (and MAKEMKV_KEY) environment variables.
func (c *Config) ApplyEnv() {
	if v := os.Getenv("DOWNGOAT_LISTEN"); v != "" {
		c.ListenAddr = v
	}
	if v := os.Getenv("DOWNGOAT_DOWNLOAD_DIR"); v != "" {
		c.DownloadDir = v
	}
	if v := os.Getenv("DOWNGOAT_RIP_DIR"); v != "" {
		c.RipDir = v
	}
	if v := os.Getenv("DOWNGOAT_STATE_DIR"); v != "" {
		c.StateDir = v
	}
	if v, ok := envInt("DOWNGOAT_MAX_DOWNLOADS"); ok {
		c.MaxConcurrentDownloads = v
	}
	if v, ok := envInt("DOWNGOAT_MAX_ENCODES"); ok {
		c.MaxConcurrentEncodes = v
	}
	if v, ok := envInt64("DOWNGOAT_RATE_LIMIT"); ok {
		c.RateLimitBytesPerSec = v
	}
	if v, ok := envBool("DOWNGOAT_AUTO_EXTRACT"); ok {
		c.AutoExtract = v
	}
	if v, ok := envBool("DOWNGOAT_DELETE_ARCHIVE"); ok {
		c.DeleteArchiveOnExtract = v
	}
	if v, ok := envInt64("DOWNGOAT_MIN_FREE_MB"); ok {
		c.MinFreeSpaceMB = v
	}
	if v, ok := envBool("DOWNGOAT_AUTO_REENCODE"); ok {
		c.AutoReencode = v
	}
	if v, ok := envBool("DOWNGOAT_REENCODE_AUDIO"); ok {
		c.ReencodeAudio = v
	}
	if v, ok := envBool("DOWNGOAT_KEEP_ORIGINAL"); ok {
		c.KeepOriginal = v
	}
	if v := os.Getenv("DOWNGOAT_OUTPUT_SUFFIX"); v != "" {
		c.OutputSuffix = v
	}
	if v, ok := envFloat("DOWNGOAT_VMAF_TARGET"); ok {
		c.VMAFTarget = v
	}
	if v, ok := envInt("DOWNGOAT_VMAF_SUBSAMPLE"); ok {
		c.VMAFSubsample = v
	}
	if v, ok := envInt("DOWNGOAT_QSV_INITIAL_Q"); ok {
		c.QSVInitialQ = v
	}
	if v := os.Getenv("DOWNGOAT_QSV_PRESET"); v != "" {
		c.QSVPreset = v
	}
	if v, ok := envFloat("DOWNGOAT_MIN_SAVINGS_PCT"); ok {
		c.MinSavingsPercent = v
	}
	if v := os.Getenv("DOWNGOAT_FFMPEG_BIN"); v != "" {
		c.FFmpegBin = v
	}
	if v := os.Getenv("DOWNGOAT_FFPROBE_BIN"); v != "" {
		c.FFprobeBin = v
	}
	if v := os.Getenv("DOWNGOAT_DEVICE"); v != "" {
		c.Device = v
	}
	if v, ok := envInt("DOWNGOAT_POLL_INTERVAL"); ok {
		c.PollIntervalSec = v
	}
	if v, ok := envBool("DOWNGOAT_AUTO_RIP"); ok {
		c.AutoRip = v
	}
	if v, ok := envBool("DOWNGOAT_PICK_TITLE"); ok {
		c.PickTitle = v
	}
	if v, ok := envBool("DOWNGOAT_AUTO_EJECT"); ok {
		c.AutoEject = v
	}
	if v, ok := envBool("DOWNGOAT_MOVIE_SUBDIR"); ok {
		c.CreateMovieSubdir = v
	}
	if v, ok := envInt("DOWNGOAT_MIN_TITLE_SEC"); ok {
		c.MinTitleLengthSec = v
	}
	if v := os.Getenv("DOWNGOAT_MAKEMKV_BIN"); v != "" {
		c.MakeMKVBin = v
	}
	if v := os.Getenv("DOWNGOAT_MAKEMKV_KEY"); v != "" {
		c.MakeMKVKey = strings.TrimSpace(v)
	} else if v := os.Getenv("MAKEMKV_KEY"); v != "" {
		c.MakeMKVKey = strings.TrimSpace(v)
	}
	if v := os.Getenv("DOWNGOAT_EJECT_BIN"); v != "" {
		c.EjectBin = v
	}
	if v := os.Getenv("DOWNGOAT_JELLYFIN_MOVIES_DIR"); v != "" {
		c.JellyfinMoviesDir = v
	}
	if v := os.Getenv("DOWNGOAT_JELLYFIN_TV_DIR"); v != "" {
		c.JellyfinTVDir = v
	}
	if v, ok := envBool("DOWNGOAT_JELLYFIN_AUTO_COPY"); ok {
		c.JellyfinAutoCopy = v
	}
	if v := os.Getenv("DOWNGOAT_OMDB_API_KEY"); v != "" {
		c.OMDbAPIKey = v
	}
}

// Validate normalizes and checks config bounds.
func (c *Config) Validate() error {
	if c.MaxConcurrentDownloads < 1 {
		c.MaxConcurrentDownloads = 1
	}
	if c.MaxConcurrentDownloads > 16 {
		c.MaxConcurrentDownloads = 16
	}
	if c.MaxConcurrentEncodes < 1 {
		c.MaxConcurrentEncodes = 1
	}
	if c.MaxConcurrentEncodes > 4 {
		c.MaxConcurrentEncodes = 4
	}
	if c.RateLimitBytesPerSec < 0 {
		c.RateLimitBytesPerSec = 0
	}
	if c.MinFreeSpaceMB < 0 {
		c.MinFreeSpaceMB = 0
	}
	if c.VMAFTarget < 50 || c.VMAFTarget > 99.5 {
		return fmt.Errorf("vmaf_target must be between 50 and 99.5")
	}
	if c.QSVMinQ < 1 {
		c.QSVMinQ = 1
	}
	if c.QSVMaxQ > 51 {
		c.QSVMaxQ = 51
	}
	if c.QSVMinQ > c.QSVMaxQ {
		c.QSVMinQ, c.QSVMaxQ = 14, 34
	}
	if c.QSVInitialQ < c.QSVMinQ {
		c.QSVInitialQ = c.QSVMinQ
	}
	if c.QSVInitialQ > c.QSVMaxQ {
		c.QSVInitialQ = c.QSVMaxQ
	}
	if c.QSVPreset == "" {
		c.QSVPreset = "medium"
	}
	if c.OutputSuffix == "" {
		c.OutputSuffix = "_encoded"
	}
	if c.MinSavingsPercent < 0 {
		c.MinSavingsPercent = 0
	}
	if c.MinSavingsPercent > 90 {
		c.MinSavingsPercent = 90
	}
	if c.FFmpegBin == "" {
		c.FFmpegBin = "ffmpeg"
	}
	if c.FFprobeBin == "" {
		c.FFprobeBin = "ffprobe"
	}
	c.Device = strings.TrimSpace(c.Device)
	if c.Device == "" {
		c.Device = "auto"
	}
	if c.PollIntervalSec < 1 {
		c.PollIntervalSec = 1
	}
	if c.PollIntervalSec > 60 {
		c.PollIntervalSec = 60
	}
	if c.MinTitleLengthSec < 0 {
		c.MinTitleLengthSec = 0
	}
	if c.MinTitleLengthSec > 21600 {
		c.MinTitleLengthSec = 21600
	}
	if c.MakeMKVBin == "" {
		c.MakeMKVBin = "makemkvcon"
	}
	c.MakeMKVKey = strings.TrimSpace(c.MakeMKVKey)
	if c.EjectBin == "" {
		c.EjectBin = "eject"
	}
	c.OMDbAPIKey = strings.TrimSpace(c.OMDbAPIKey)
	for _, p := range []*string{&c.JellyfinMoviesDir, &c.JellyfinTVDir} {
		if *p = strings.TrimSpace(*p); *p == "" {
			continue
		}
		if !filepath.IsAbs(*p) {
			return fmt.Errorf("Jellyfin folder must be an absolute path: %s", *p)
		}
		*p = filepath.Clean(*p)
	}
	return nil
}

// Store manages persisted runtime settings with thread-safe access.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// NewStore creates a config store, loading any persisted overrides from StateDir/config.json.
func NewStore(initial Config) (*Store, error) {
	if err := os.MkdirAll(initial.StateDir, 0o755); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	if err := os.MkdirAll(initial.DownloadDir, 0o755); err != nil {
		return nil, fmt.Errorf("create download dir: %w", err)
	}
	if ripDir := initial.EffectiveRipDir(); ripDir != initial.DownloadDir {
		if err := os.MkdirAll(ripDir, 0o755); err != nil {
			return nil, fmt.Errorf("create rip dir: %w", err)
		}
	}

	path := filepath.Join(initial.StateDir, "config.json")
	cfg := initial

	// Load saved settings if present (preserving CLI/env paths, listen addr, and binaries).
	if data, err := os.ReadFile(path); err == nil {
		saved := initial
		if err := json.Unmarshal(data, &saved); err == nil {
			saved.ListenAddr = initial.ListenAddr
			saved.DownloadDir = initial.DownloadDir
			saved.RipDir = initial.RipDir
			saved.StateDir = initial.StateDir
			if saved.FFmpegBin == "" {
				saved.FFmpegBin = initial.FFmpegBin
			}
			if saved.FFprobeBin == "" {
				saved.FFprobeBin = initial.FFprobeBin
			}
			if saved.MakeMKVBin == "" {
				saved.MakeMKVBin = initial.MakeMKVBin
			}
			if initial.MakeMKVKey != "" {
				saved.MakeMKVKey = initial.MakeMKVKey
			}
			if saved.EjectBin == "" {
				saved.EjectBin = initial.EjectBin
			}
			if saved.JellyfinMoviesDir == "" {
				saved.JellyfinMoviesDir = initial.JellyfinMoviesDir
			}
			if saved.JellyfinTVDir == "" {
				saved.JellyfinTVDir = initial.JellyfinTVDir
			}
			cfg = saved
		}
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	s := &Store{path: path, cfg: cfg}
	_ = s.saveLocked()
	return s, nil
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Update applies a mutation function, validates, and atomically persists config.
func (s *Store) Update(fn func(*Config)) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.cfg
	fn(&next)
	// Paths and listen addr remain immutable at runtime.
	next.ListenAddr = s.cfg.ListenAddr
	next.DownloadDir = s.cfg.DownloadDir
	next.RipDir = s.cfg.RipDir
	next.StateDir = s.cfg.StateDir
	if err := next.Validate(); err != nil {
		return s.cfg, err
	}
	for _, p := range [][2]string{{s.cfg.JellyfinMoviesDir, next.JellyfinMoviesDir}, {s.cfg.JellyfinTVDir, next.JellyfinTVDir}} {
		if p[1] == "" || p[1] == p[0] {
			continue
		}
		if st, err := os.Stat(p[1]); err != nil || !st.IsDir() {
			return s.cfg, fmt.Errorf("Jellyfin folder not found: %s (in Docker, use the path inside the container)", p[1])
		}
	}
	s.cfg = next
	if err := s.saveLocked(); err != nil {
		return s.cfg, err
	}
	return s.cfg, nil
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func envInt(key string) (int, bool) {
	v := os.Getenv(key)
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

func envInt64(key string) (int64, bool) {
	v := os.Getenv(key)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

func envFloat(key string) (float64, bool) {
	v := os.Getenv(key)
	if v == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	return f, err == nil
}

func envBool(key string) (bool, bool) {
	v := os.Getenv(key)
	if v == "" {
		return false, false
	}
	b, err := strconv.ParseBool(v)
	return b, err == nil
}
