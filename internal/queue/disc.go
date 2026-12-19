package queue

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"downgoat/internal/drive"
)

// interruptedByRestart marks rips that were cut off by the service stopping, not by the disc.
const interruptedByRestart = "Interrupted by service restart"

// handledDisc remembers the disc that was already given its one automatic rip.
// It stays set until the disc is taken out, so a failed disc is never
// re-attempted on its own.
type handledDisc struct {
	label   string
	size    int64
	ejected bool // we opened the tray ourselves
}

func discOf(st drive.Status) *handledDisc {
	return &handledDisc{label: st.DiscLabel, size: st.DiscSizeBytes}
}

// matches reports whether st is the same disc. A freshly loaded disc may be
// "ready" before its label can be read, so a missing label matches any label.
func (h *handledDisc) matches(st drive.Status) bool {
	return h != nil && h.size == st.DiscSizeBytes &&
		(h.label == st.DiscLabel || h.label == "" || st.DiscLabel == "")
}

// trackDiscLocked updates the handled disc from a fresh drive status.
func (m *Manager) trackDiscLocked(st drive.Status) {
	switch st.State {
	case drive.StateTrayOpen:
		m.handled = nil
	case drive.StateNoDisc, drive.StateDisconnected:
		// A drive struggling with a bad disc can briefly report this with the
		// disc still inside, so it only counts after an eject.
		if m.handled != nil && m.handled.ejected {
			m.handled = nil
		}
	case drive.StateDiscReady:
		if m.hasActiveOrQueuedRipLocked() || m.handled.matches(st) {
			label := st.DiscLabel
			ejected := false
			if m.handled.matches(st) {
				ejected = m.handled.ejected
				if label == "" {
					label = m.handled.label
				}
			}
			m.handled = &handledDisc{label: label, size: st.DiscSizeBytes, ejected: ejected}
		}
	}
}

// restoreHandledLocked keeps a restart from re-attempting the disc that is
// still in the drive. Rips cut off by the restart itself do start again.
func (m *Manager) restoreHandledLocked(st drive.Status) {
	if st.State != drive.StateDiscReady {
		return
	}
	for _, j := range m.jobs { // newest first
		if !j.IsDisc() {
			continue
		}
		// device|label|size, as seen by the drive. The job's own label may have
		// been filled in by MakeMKV and can differ.
		_, rest, _ := strings.Cut(j.DiscFingerprint, "|")
		i := strings.LastIndex(rest, "|")
		if i < 0 {
			continue
		}
		size, err := strconv.ParseInt(rest[i+1:], 10, 64)
		if err != nil {
			continue
		}
		if h := (&handledDisc{label: rest[:i], size: size}); h.matches(st) {
			if j.Error != interruptedByRestart {
				m.handled = h
			}
			return
		}
	}
}

// ejectAfterJob opens the tray and notes the outcome in the job log.
func (m *Manager) ejectAfterJob(id, ejectBin, device string) {
	ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
	defer cancel()
	if err := m.discRunner.EjectDrive(ctx, ejectBin, device); err != nil {
		m.appendLog(id, fmt.Sprintf("Auto-eject warning: %v", err))
		return
	}
	m.appendLog(id, fmt.Sprintf("Ejected disc from %s", device))
	m.markEjected()
}

func (m *Manager) markEjected() {
	m.mu.Lock()
	if m.handled != nil {
		m.handled.ejected = true
	}
	m.mu.Unlock()
	m.wakeWatcher()
}

// failDisc fails a job whose disc could not be scanned or ripped, and ejects
// the disc. Canceled jobs and a service shutdown leave the disc where it is.
func (m *Manager) failDisc(ctx context.Context, id, ejectBin, device string, err error) {
	if m.rootCtx.Err() != nil {
		m.failJob(id, errors.New(interruptedByRestart))
		return
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		m.failJob(id, err)
		return
	}
	m.failJob(id, err)

	var name string
	var eject bool
	m.mu.RLock()
	if job, ok := m.jobMap[id]; ok {
		name, eject = job.DiscLabel, job.AutoEject
	}
	m.mu.RUnlock()
	log.Printf("disc %q failed: %v", name, err)

	if eject {
		m.ejectAfterJob(id, ejectBin, device)
	}
	m.appendLog(id, "Not trying this disc again on its own. Put it back in, or press Retry with the disc loaded, for another attempt.")
	m.mu.Lock()
	_ = m.saveStateLocked()
	m.mu.Unlock()
	m.notifySubscribers()
}

var readErrorRE = regexp.MustCompile(`Error '([^']*)' occurred while reading '([^']*)' at offset '(\d+)'`)

// readErrors collects MakeMKV's read errors, so a failed rip can say what
// went wrong instead of only that no file was produced.
type readErrors struct {
	count       int
	medium      bool
	first, last int64
}

func (r *readErrors) add(line string) {
	g := readErrorRE.FindStringSubmatch(line)
	if g == nil {
		return
	}
	off, err := strconv.ParseInt(g[3], 10, 64)
	if err != nil {
		return
	}
	if r.count == 0 || off < r.first {
		r.first = off
	}
	if off > r.last {
		r.last = off
	}
	r.count++
	if strings.Contains(strings.ToUpper(g[1]), "MEDIUM ERROR") {
		r.medium = true
	}
}

// explain wraps err with the read errors seen, if any.
func (r *readErrors) explain(err error) error {
	if r.count == 0 || errors.Is(err, context.Canceled) {
		return err
	}
	gb := func(n int64) string { return fmt.Sprintf("%.2f GB", float64(n)/1e9) }
	where := "at " + gb(r.first)
	if gb(r.first) != gb(r.last) {
		where = fmt.Sprintf("between %s and %s", gb(r.first), gb(r.last))
	}
	if r.medium {
		return fmt.Errorf("the drive could not read the disc %s (uncorrectable medium error) — usually dirt, a scratch or a worn disc: %w", where, err)
	}
	return fmt.Errorf("read errors %s: %w", where, err)
}
