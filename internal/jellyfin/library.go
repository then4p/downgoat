package jellyfin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ErrExists means the library already has this movie or episode.
var ErrExists = errors.New("already in the Jellyfin library")

// Item is a fully identified movie or TV episode.
type Item struct {
	MediaType string
	Title     string
	Year      int
	IMDbID    string
	Season    int
	Episode   int
}

// Validate normalizes the item and checks that it can be filed in a library.
func (it *Item) Validate() error {
	it.Title = strings.TrimSpace(it.Title)
	if safeName(it.Title) == "" {
		return errors.New("enter a title")
	}
	if it.Year < 1888 || it.Year > time.Now().Year()+2 {
		return errors.New("enter a valid release year")
	}
	it.IMDbID = cleanID(it.IMDbID)
	switch it.MediaType {
	case MediaMovie:
		it.Season, it.Episode = 0, 0
	case MediaTV:
		if it.Season < 0 || it.Season > 99 {
			return errors.New("enter a valid season (0 = specials)")
		}
		if it.Episode < 1 || it.Episode > 999 {
			return errors.New("enter a valid episode number")
		}
	default:
		return errors.New("media type must be movie or tv")
	}
	return nil
}

// safeName makes a title usable as a single path element.
func safeName(s string) string {
	s = strings.NewReplacer(": ", " - ", ":", "-", "/", "-", "\\", "-").Replace(s)
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`<>"|?*`, r) {
			return -1
		}
		return r
	}, s)
	s = reSpaces.ReplaceAllString(s, " ")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60]) // stays below the 255-byte name limit, even for 3-byte scripts
	}
	return strings.Trim(s, " .")
}

var reFolderID = regexp.MustCompile(`(?i)\[imdbid[-=](tt\d+)\]`)

// Destination returns where the item belongs in the library at root, reusing existing
// folders. It returns ErrExists if the library already has the item.
func Destination(root string, it Item, ext string) (string, error) {
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return "", fmt.Errorf("Jellyfin folder not found: %s", root)
	}
	base := fmt.Sprintf("%s (%d)", safeName(it.Title), it.Year)
	folder := base
	if it.IMDbID != "" {
		folder += " [imdbid-" + it.IMDbID + "]"
	}
	existing, err := existingFolder(root, base, it)
	if err != nil {
		return "", err
	}
	if existing != "" {
		folder = existing
	}
	dir := filepath.Join(root, folder)

	if it.MediaType == MediaMovie {
		if f := findVideo(dir, func(string) bool { return true }); f != "" {
			return "", fmt.Errorf("%w: %s", ErrExists, filepath.Join(dir, f))
		}
		return filepath.Join(dir, folder+ext), nil
	}

	dir = filepath.Join(dir, seasonFolder(dir, it.Season))
	reEp := regexp.MustCompile(fmt.Sprintf(`(?i)\bS0*%dE0*%d(?:\D|$)`, it.Season, it.Episode))
	if f := findVideo(dir, reEp.MatchString); f != "" {
		return "", fmt.Errorf("%w: %s", ErrExists, filepath.Join(dir, f))
	}
	return filepath.Join(dir, fmt.Sprintf("%s S%02dE%02d%s", base, it.Season, it.Episode, ext)), nil
}

func existingFolder(root, base string, it Item) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("read Jellyfin folder: %w", err)
	}
	titleOnly := ""
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if m := reFolderID.FindStringSubmatch(name); m != nil && it.IMDbID != "" {
			if strings.EqualFold(m[1], it.IMDbID) {
				return name, nil
			}
			continue // same name, different title
		}
		lower, want := strings.ToLower(name), strings.ToLower(base)
		if lower == want || strings.HasPrefix(lower, want+" [") {
			return name, nil
		}
		if it.MediaType == MediaTV && strings.EqualFold(name, safeName(it.Title)) {
			titleOnly = name
		}
	}
	return titleOnly, nil
}

var reSeasonDir = regexp.MustCompile(`(?i)^(?:season|staffel)\s*(\d+)$`)

func seasonFolder(showDir string, season int) string {
	entries, _ := os.ReadDir(showDir)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if season == 0 && strings.EqualFold(e.Name(), "specials") {
			return e.Name()
		}
		if m := reSeasonDir.FindStringSubmatch(e.Name()); m != nil {
			if n, _ := strconv.Atoi(m[1]); n == season {
				return e.Name()
			}
		}
	}
	return fmt.Sprintf("Season %02d", season)
}

func findVideo(dir string, match func(string) bool) string {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".ts", ".m2ts", ".iso", ".wmv", ".webm":
			if !e.IsDir() && match(e.Name()) {
				return e.Name()
			}
		}
	}
	return ""
}

const copyChunk = 16 << 20

// Copy copies src to dest through a temporary file, so Jellyfin never sees a partial
// video. It never overwrites dest and removes what it created if it fails.
func Copy(ctx context.Context, src, dest string, onProgress func(copied, total int64)) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}

	created, err := mkdirs(filepath.Dir(dest))
	tmp := filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+".part")
	if len(tmp)-len(filepath.Dir(dest)) > 250 {
		tmp = filepath.Join(filepath.Dir(dest), ".downgoat-copy.part")
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
			for i := len(created) - 1; i >= 0; i-- {
				_ = os.Remove(created[i]) // only succeeds when empty
			}
		}
	}()
	if err != nil {
		return err
	}

	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o664)
	if err != nil {
		return err
	}
	var copied int64
	for {
		if err = ctx.Err(); err != nil {
			break
		}
		var n int64
		n, err = io.CopyN(out, in, copyChunk)
		copied += n
		if onProgress != nil {
			onProgress(copied, st.Size())
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			break
		}
	}
	if err == nil && copied != st.Size() {
		err = fmt.Errorf("copied %d of %d bytes; the rip changed during the copy", copied, st.Size())
	}
	if err == nil {
		_ = out.Chmod(0o664) // independent of umask, so the library group can manage it
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if _, serr := os.Lstat(dest); serr == nil {
		return fmt.Errorf("%w: %s", ErrExists, dest)
	}
	return os.Rename(tmp, dest)
}

// mkdirs creates dir and missing parents with the permissions of the nearest existing
// parent, and returns the directories it created, outermost first.
func mkdirs(dir string) ([]string, error) {
	parent, err := os.Stat(dir)
	if err == nil {
		if !parent.IsDir() {
			return nil, fmt.Errorf("not a folder: %s", dir)
		}
		return nil, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	created, err := mkdirs(filepath.Dir(dir))
	if err != nil {
		return created, err
	}
	parent, err = os.Stat(filepath.Dir(dir))
	if err != nil {
		return created, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return created, err
	}
	created = append(created, dir)
	_ = os.Chmod(dir, parent.Mode().Perm()|0o700|parent.Mode()&os.ModeSetgid)
	return created, nil
}
