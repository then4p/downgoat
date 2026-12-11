package disk

import (
	"fmt"
	"path/filepath"
	"syscall"
)

// Usage describes filesystem capacity for a directory.
type Usage struct {
	Path       string `json:"path"`
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	AvailBytes uint64 `json:"avail_bytes"` // available to non-root user
}

// GetUsage returns disk space metrics for path (falling back to parent if path doesn't exist yet).
func GetUsage(path string) (Usage, error) {
	target := path
	var st syscall.Statfs_t
	err := syscall.Statfs(target, &st)
	if err != nil {
		parent := filepath.Dir(target)
		if parent != target {
			err = syscall.Statfs(parent, &st)
			target = parent
		}
	}
	if err != nil {
		return Usage{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	bsize := uint64(st.Bsize)
	return Usage{
		Path:       target,
		TotalBytes: st.Blocks * bsize,
		FreeBytes:  st.Bfree * bsize,
		AvailBytes: st.Bavail * bsize,
	}, nil
}

// CheckSpace ensures at least requiredBytes + bufferBytes are available at path.
func CheckSpace(path string, requiredBytes uint64, bufferBytes uint64) (Usage, error) {
	usage, err := GetUsage(path)
	if err != nil {
		return Usage{}, err
	}
	needed := requiredBytes + bufferBytes
	if needed < requiredBytes { // overflow guard
		return usage, fmt.Errorf("required disk space overflow")
	}
	if usage.AvailBytes < needed {
		return usage, fmt.Errorf(
			"insufficient disk space in %s: need %s (content %s + %s safety buffer), available %s",
			path,
			FormatBytes(needed),
			FormatBytes(requiredBytes),
			FormatBytes(bufferBytes),
			FormatBytes(usage.AvailBytes),
		)
	}
	return usage, nil
}

// FormatBytes formats a byte count into a human-readable string.
func FormatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit && exp < 5; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
