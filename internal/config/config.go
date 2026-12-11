package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// Config holds runtime configuration for downgoat.
type Config struct {
	ListenAddr             string  `json:"listen_addr"`
	DownloadDir            string  `json:"download_dir"`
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
	}
}

// ApplyEnv overrides config fields from DOWNGOAT_* environment variables.
func (c *Config) ApplyEnv() {
	if v := os.Getenv("DOWNGOAT_LISTEN"); v != "" {
		c.ListenAddr = v
	}
	if v := os.Getenv("DOWNGOAT_DOWNLOAD_DIR"); v != "" {
		c.DownloadDir = v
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

	path := filepath.Join(initial.StateDir, "config.json")
	cfg := initial

	// Load saved settings if present (preserving CLI/env paths & listen addr).
	if data, err := os.ReadFile(path); err == nil {
		var saved Config
		if err := json.Unmarshal(data, &saved); err == nil {
			saved.ListenAddr = initial.ListenAddr
			saved.DownloadDir = initial.DownloadDir
			saved.StateDir = initial.StateDir
			if saved.FFmpegBin == "" {
				saved.FFmpegBin = initial.FFmpegBin
			}
			if saved.FFprobeBin == "" {
				saved.FFprobeBin = initial.FFprobeBin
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
	next.StateDir = s.cfg.StateDir
	if err := next.Validate(); err != nil {
		return s.cfg, err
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
