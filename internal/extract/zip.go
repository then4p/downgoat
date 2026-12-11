package extract

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"downgoat/internal/disk"
)

// ZipInfo summarizes a ZIP archive before extraction.
type ZipInfo struct {
	FileCount              int    `json:"file_count"`
	TotalUncompressedBytes uint64 `json:"total_uncompressed_bytes"`
	NeedsSubdir            bool   `json:"needs_subdir"`
}

// Result describes the outcome of extracting a ZIP archive.
type Result struct {
	TargetDir      string   `json:"target_dir"`
	ExtractedFiles []string `json:"extracted_files"`
	TotalBytes     uint64   `json:"total_bytes"`
}

// ProgressFunc reports extraction progress.
type ProgressFunc func(doneBytes, totalBytes uint64, currentFile string)

// IsZipFile returns true if the file has a .zip extension or ZIP magic header.
func IsZipFile(path string) bool {
	if strings.HasSuffix(strings.ToLower(path), ".zip") {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	return hdr[0] == 'P' && hdr[1] == 'K' && (hdr[2] == 3 || hdr[2] == 5) && (hdr[3] == 4 || hdr[3] == 6)
}

// InspectZip inspects archive entries, validates safety, and calculates uncompressed size.
func InspectZip(zipPath string) (ZipInfo, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return ZipInfo{}, fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer zr.Close()

	var info ZipInfo
	topEntries := make(map[string]struct{})

	for _, f := range zr.File {
		clean, err := sanitizeEntryName(f.Name)
		if err != nil {
			return ZipInfo{}, err
		}
		if clean == "" {
			continue
		}
		parts := strings.Split(clean, "/")
		if len(parts) > 0 && parts[0] != "" {
			topEntries[parts[0]] = struct{}{}
		}
		if f.FileInfo().IsDir() {
			continue
		}
		info.FileCount++
		next := info.TotalUncompressedBytes + f.UncompressedSize64
		if next < info.TotalUncompressedBytes {
			return ZipInfo{}, fmt.Errorf("zip uncompressed size overflow")
		}
		info.TotalUncompressedBytes = next
	}

	// If archive has multiple top-level entries, extract into a dedicated subfolder.
	info.NeedsSubdir = len(topEntries) > 1
	return info, nil
}

// ExtractZip validates available disk space and safely extracts zipPath into destDir.
func ExtractZip(ctx context.Context, zipPath, destDir string, minFreeBufferBytes uint64, onProgress ProgressFunc) (Result, error) {
	info, err := InspectZip(zipPath)
	if err != nil {
		return Result{}, err
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create extract dir: %w", err)
	}

	// Verify free disk space BEFORE extracting anything.
	if _, err := disk.CheckSpace(destDir, info.TotalUncompressedBytes, minFreeBufferBytes); err != nil {
		return Result{}, err
	}

	targetDir := destDir
	if info.NeedsSubdir {
		stem := strings.TrimSuffix(filepath.Base(zipPath), filepath.Ext(zipPath))
		if stem == "" {
			stem = "extracted"
		}
		targetDir = filepath.Join(destDir, stem)
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return Result{}, fmt.Errorf("create extract subdir: %w", err)
		}
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return Result{}, fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer zr.Close()

	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return Result{}, err
	}

	var extracted []string
	var doneBytes uint64
	cleanupOnErr := func() {
		for _, p := range extracted {
			_ = os.Remove(p)
		}
	}

	buf := make([]byte, 256*1024)
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			cleanupOnErr()
			return Result{}, err
		}

		rel, err := sanitizeEntryName(f.Name)
		if err != nil {
			cleanupOnErr()
			return Result{}, err
		}
		if rel == "" {
			continue
		}

		// Skip macOS resource fork junk directories.
		if strings.HasPrefix(rel, "__MACOSX/") || rel == "__MACOSX" {
			continue
		}

		outPath := filepath.Join(absTarget, filepath.FromSlash(rel))
		if !strings.HasPrefix(outPath, absTarget+string(os.PathSeparator)) && outPath != absTarget {
			cleanupOnErr()
			return Result{}, fmt.Errorf("zip entry escapes target directory: %s", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(outPath, 0o755); err != nil {
				cleanupOnErr()
				return Result{}, err
			}
			continue
		}

		// Reject symlinks for safety.
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}

		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			cleanupOnErr()
			return Result{}, err
		}

		written, err := extractEntry(ctx, f, outPath, buf, func(n uint64) {
			doneBytes += n
			if onProgress != nil {
				onProgress(doneBytes, info.TotalUncompressedBytes, rel)
			}
		})
		if err != nil {
			_ = os.Remove(outPath)
			cleanupOnErr()
			return Result{}, fmt.Errorf("extract %s: %w", rel, err)
		}
		_ = written
		if !f.Modified.IsZero() {
			_ = os.Chtimes(outPath, f.Modified, f.Modified)
		}
		extracted = append(extracted, outPath)
	}

	return Result{
		TargetDir:      absTarget,
		ExtractedFiles: extracted,
		TotalBytes:     doneBytes,
	}, nil
}

func extractEntry(ctx context.Context, f *zip.File, outPath string, buf []byte, onChunk func(uint64)) (uint64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	mode := f.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}

	// Guard against zip headers that under-report uncompressed size by more than 16 MiB.
	maxAllowed := f.UncompressedSize64 + 16*1024*1024
	if maxAllowed < f.UncompressedSize64 {
		maxAllowed = f.UncompressedSize64
	}

	var written uint64
	for {
		if err := ctx.Err(); err != nil {
			out.Close()
			return written, err
		}
		n, rerr := rc.Read(buf)
		if n > 0 {
			written += uint64(n)
			if written > maxAllowed {
				out.Close()
				return written, fmt.Errorf("entry %s exceeds declared uncompressed size", f.Name)
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				return written, werr
			}
			if onChunk != nil {
				onChunk(uint64(n))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return written, rerr
		}
	}

	if err := out.Close(); err != nil {
		return written, err
	}
	return written, nil
}

func sanitizeEntryName(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	norm := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("zip entry has absolute path: %s", name)
	}
	cleaned := filepath.ToSlash(filepath.Clean(norm))
	if cleaned == "." {
		return "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("zip entry contains path traversal: %s", name)
	}
	return cleaned, nil
}
