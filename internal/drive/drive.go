package drive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Linux CD-ROM ioctl constants (<linux/cdrom.h>).
const (
	ioctlCDROMEject       = 0x5309
	ioctlCDROMDriveStatus = 0x5326

	cdsNoInfo        = 0
	cdsNoDisc        = 1
	cdsTrayOpen      = 2
	cdsDriveNotReady = 3
	cdsDiscOK        = 4
)

// DriveState represents the physical state of the watched optical drive.
type DriveState string

const (
	StateDisconnected DriveState = "disconnected"
	StateNoDisc       DriveState = "no_disc"
	StateTrayOpen     DriveState = "tray_open"
	StateLoading      DriveState = "loading"
	StateDiscReady    DriveState = "disc_ready"
	StateError        DriveState = "error"
)

// Status describes the current snapshot of the optical drive.
type Status struct {
	Device        string     `json:"device"`
	Connected     bool       `json:"connected"`
	IsUSB         bool       `json:"is_usb"`
	Model         string     `json:"model,omitempty"`
	State         DriveState `json:"state"`
	DiscLabel     string     `json:"disc_label,omitempty"`
	DiscSizeBytes int64      `json:"disc_size_bytes,omitempty"`
	Fingerprint   string     `json:"fingerprint,omitempty"`
	Detail        string     `json:"detail,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// ProbeFn inspects a configured device ("auto" or "/dev/sr0") and returns its current Status.
type ProbeFn func(ctx context.Context, configuredDevice string) Status

// Probe inspects the Linux optical drive specified by configuredDevice ("auto" or e.g. "/dev/sr0").
func Probe(ctx context.Context, configuredDevice string) Status {
	now := time.Now()
	devPath, isUSB, model := resolveDevice(configuredDevice)
	if devPath == "" {
		return Status{
			Device:    configuredDevice,
			Connected: false,
			State:     StateDisconnected,
			Detail:    "No optical drive detected",
			UpdatedAt: now,
		}
	}

	st := Status{
		Device:    devPath,
		Connected: true,
		IsUSB:     isUSB,
		Model:     model,
		UpdatedAt: now,
	}

	fd, err := syscall.Open(devPath, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENODEV) {
			st.Connected = false
			st.State = StateDisconnected
			st.Detail = "Optical drive disconnected"
			return st
		}
		st.State = StateError
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) {
			st.Detail = fmt.Sprintf("Permission denied opening %s (add user to cdrom group)", devPath)
		} else {
			st.Detail = fmt.Sprintf("Cannot open %s: %v", devPath, err)
		}
		return st
	}
	defer syscall.Close(fd)

	r1, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlCDROMDriveStatus, 0)
	if errno != 0 {
		st.State = StateError
		st.Detail = fmt.Sprintf("Drive status ioctl failed: %v", errno)
		return st
	}

	switch int(r1) {
	case cdsNoDisc:
		st.State = StateNoDisc
		st.Detail = "Waiting for disc"
	case cdsTrayOpen:
		st.State = StateTrayOpen
		st.Detail = "Tray open"
	case cdsDriveNotReady:
		st.State = StateLoading
		st.Detail = "Drive spinning up…"
	case cdsDiscOK:
		st.State = StateDiscReady
		st.DiscSizeBytes = readBlockSizeBytes(filepath.Base(devPath))
		st.DiscLabel = readDiscLabel(ctx, devPath)
		st.Fingerprint = buildFingerprint(devPath, st.DiscLabel, st.DiscSizeBytes)
		if st.DiscLabel != "" {
			st.Detail = fmt.Sprintf("Disc ready: %s", st.DiscLabel)
		} else {
			st.Detail = "Disc ready"
		}
	case cdsNoInfo:
		// Some USB bridges return CDS_NO_INFO; fall back to block size > 0.
		sz := readBlockSizeBytes(filepath.Base(devPath))
		if sz > 0 {
			st.State = StateDiscReady
			st.DiscSizeBytes = sz
			st.DiscLabel = readDiscLabel(ctx, devPath)
			st.Fingerprint = buildFingerprint(devPath, st.DiscLabel, st.DiscSizeBytes)
			st.Detail = "Disc ready"
		} else {
			st.State = StateNoDisc
			st.Detail = "Waiting for disc"
		}
	default:
		st.State = StateNoDisc
		st.Detail = fmt.Sprintf("Drive status code %d", int(r1))
	}

	return st
}

// Eject opens the drive tray using ejectBin if available, falling back to Linux CDROMEJECT ioctl.
func Eject(ctx context.Context, ejectBin, device string) error {
	if device == "" || device == "auto" {
		dev, _, _ := resolveDevice("auto")
		if dev == "" {
			return fmt.Errorf("no optical drive connected")
		}
		device = dev
	}

	if ejectBin != "" {
		if path, err := exec.LookPath(ejectBin); err == nil {
			cmd := exec.CommandContext(ctx, path, device)
			if out, err := cmd.CombinedOutput(); err == nil {
				return nil
			} else {
				// Fall back to ioctl if eject CLI failed, preserving error if ioctl also fails.
				if ioctlErr := ejectIoctl(device); ioctlErr == nil {
					return nil
				}
				return fmt.Errorf("eject %s failed: %v (%s)", device, err, strings.TrimSpace(string(out)))
			}
		}
	}
	return ejectIoctl(device)
}

func ejectIoctl(device string) error {
	fd, err := syscall.Open(device, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", device, err)
	}
	defer syscall.Close(fd)
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlCDROMEject, 0)
	if errno != 0 {
		return fmt.Errorf("eject ioctl %s: %v", device, errno)
	}
	return nil
}

// resolveDevice finds the target optical block device, preferring USB-attached drives in "auto" mode.
func resolveDevice(configured string) (devPath string, isUSB bool, model string) {
	configured = strings.TrimSpace(configured)
	if configured != "" && !strings.EqualFold(configured, "auto") {
		if _, err := os.Stat(configured); err != nil {
			return "", false, ""
		}
		realPath := configured
		if resolved, err := filepath.EvalSymlinks(configured); err == nil {
			realPath = resolved
		}
		name := filepath.Base(realPath)
		return configured, isUSBBlockDevice(name), readDeviceModel(name)
	}

	matches, err := filepath.Glob("/dev/sr*")
	if err != nil || len(matches) == 0 {
		return "", false, ""
	}
	sort.Strings(matches)

	// Prefer USB-attached optical drives first.
	for _, m := range matches {
		name := filepath.Base(m)
		if isUSBBlockDevice(name) {
			return m, true, readDeviceModel(name)
		}
	}
	name := filepath.Base(matches[0])
	return matches[0], false, readDeviceModel(name)
}

func isUSBBlockDevice(blockName string) bool {
	link, err := os.Readlink(filepath.Join("/sys/block", blockName))
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(link), "/usb")
}

func readDeviceModel(blockName string) string {
	vendorBytes, _ := os.ReadFile(filepath.Join("/sys/block", blockName, "device", "vendor"))
	modelBytes, _ := os.ReadFile(filepath.Join("/sys/block", blockName, "device", "model"))
	vendor := strings.TrimSpace(string(vendorBytes))
	model := strings.TrimSpace(string(modelBytes))
	switch {
	case vendor != "" && model != "":
		return vendor + " " + model
	case model != "":
		return model
	case vendor != "":
		return vendor
	default:
		return ""
	}
}

func readBlockSizeBytes(blockName string) int64 {
	b, err := os.ReadFile(filepath.Join("/sys/block", blockName, "size"))
	if err != nil {
		return 0
	}
	sectors, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || sectors <= 0 {
		return 0
	}
	return sectors * 512
}

func readDiscLabel(ctx context.Context, devPath string) string {
	if lbl := readLabelFromUdev(devPath); lbl != "" {
		return lbl
	}
	blkidPath, err := exec.LookPath("blkid")
	if err != nil {
		return ""
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, blkidPath, "-o", "value", "-s", "LABEL", devPath).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func readLabelFromUdev(devPath string) string {
	realDev, err := filepath.EvalSymlinks(devPath)
	if err != nil {
		realDev = devPath
	}
	entries, err := os.ReadDir("/dev/disk/by-label")
	if err != nil {
		return ""
	}
	for _, e := range entries {
		full := filepath.Join("/dev/disk/by-label", e.Name())
		target, err := filepath.EvalSymlinks(full)
		if err != nil {
			continue
		}
		if target == realDev {
			return unescapeUdevName(e.Name())
		}
	}
	return ""
}

// unescapeUdevName decodes udev \xHH escapes (e.g. \x20 -> space).
func unescapeUdevName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return strings.TrimSpace(b.String())
}

func buildFingerprint(device, label string, sizeBytes int64) string {
	return fmt.Sprintf("%s|%s|%d", device, label, sizeBytes)
}
