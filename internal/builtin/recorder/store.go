package recorder

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// manifest describes one finished recording. It is written as manifest.json
// inside the zip and also alongside it, so the dashboard can list recordings
// without decompressing anything.
type manifest struct {
	ID        string          `json:"id"`
	GuildID   string          `json:"guild_id"`
	ChannelID string          `json:"channel_id"`
	Title     string          `json:"title"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
	StartedBy string          `json:"started_by"`
	Speakers  []manifestTrack `json:"speakers"`
	// Reason records why the recording stopped: "command", "empty_channel",
	// or "shutdown". Useful when reviewing a surprise short recording.
	Reason string `json:"reason"`
	// Notes carries anything the operator should know, e.g. that ffmpeg was
	// unavailable so the tracks are raw length-prefixed Opus.
	Notes []string `json:"notes,omitempty"`
}

type manifestTrack struct {
	UserID    string  `json:"user_id"`
	Tag       string  `json:"tag"`
	File      string  `json:"file"`
	Frames    int     `json:"frames"`
	Bytes     int     `json:"bytes"`
	DurationS float64 `json:"duration_s"`
	// T0Offset is seconds from the recording start when this speaker first
	// produced audio. Downstream merges use it to share one clock.
	T0Offset float64 `json:"t0_offset"`
}

// store owns the recordings directory: creation, listing, zipping, retention
// and deletion. Every filesystem path derived from a request goes through
// validateID first.
type store struct {
	dir string
	// retention is how long a recording is kept before the sweep removes it.
	retention time.Duration
}

func newStore(dir string, retention time.Duration) *store {
	return &store{dir: dir, retention: retention}
}

// validateID accepts only the recording ids this store generates: a UTC
// timestamp in the form 20060102T150405Z plus an optional -N collision suffix.
// Anything else is rejected so a request can never influence a path.
func validateID(id string) error {
	if id == "" || len(id) > 40 {
		return fmt.Errorf("invalid recording id")
	}
	base := id
	if _, suffix, ok := strings.Cut(id, "-"); ok {
		base = id[:len(id)-len(suffix)-1]
		if suffix == "" {
			return fmt.Errorf("invalid recording id")
		}
		for _, c := range suffix {
			if c < '0' || c > '9' {
				return fmt.Errorf("invalid recording id")
			}
		}
	}
	if _, err := time.Parse("20060102T150405Z", base); err != nil {
		return fmt.Errorf("invalid recording id")
	}
	return nil
}

func (s *store) idPath(id string) (string, error) {
	if err := validateID(id); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, id+".zip")
	// Belt and braces: after joining, the result must still live under s.dir.
	rel, err := filepath.Rel(s.dir, path)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid recording path")
	}
	return path, nil
}

// newID returns a fresh recording id, disambiguating same-second starts.
func (s *store) newID(now time.Time) string {
	base := now.UTC().Format("20060102T150405Z")
	id := base
	for n := 1; ; n++ {
		if _, err := os.Stat(filepath.Join(s.dir, id+".zip")); os.IsNotExist(err) {
			if _, err := os.Stat(filepath.Join(s.dir, id)); os.IsNotExist(err) {
				return id
			}
		}
		id = fmt.Sprintf("%s-%d", base, n)
	}
}

// list returns every recording, newest first.
func (s *store) list() ([]manifest, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []manifest
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".zip") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".zip")
		if validateID(id) != nil {
			continue
		}
		m, err := s.readManifest(id)
		if err != nil {
			// A zip without a readable manifest is still a recording; surface it
			// with what the filename tells us rather than hiding it.
			info, _ := e.Info()
			m = manifest{ID: id}
			if info != nil {
				m.EndedAt = info.ModTime()
				m.StartedAt = info.ModTime()
			}
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// readManifest pulls manifest.json out of a finished zip.
func (s *store) readManifest(id string) (manifest, error) {
	var m manifest
	path, err := s.idPath(id)
	if err != nil {
		return m, err
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return m, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "manifest.json" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return m, err
		}
		defer rc.Close()
		if err := json.NewDecoder(io.LimitReader(rc, 4<<20)).Decode(&m); err != nil {
			return m, err
		}
		return m, nil
	}
	return m, fmt.Errorf("manifest.json missing from %s", id)
}

// delete removes one recording. The id is validated before any unlink.
func (s *store) delete(id string) error {
	path, err := s.idPath(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	// Also drop the working directory if one was left behind by a crash.
	if err := validateID(id); err == nil {
		_ = os.RemoveAll(filepath.Join(s.dir, id))
	}
	return nil
}

// sweep removes recordings older than the retention window. It is safe to run
// on every startup and on a ticker: the age comes from the id (UTC timestamp),
// so a file whose manifest is corrupt or missing still expires.
func (s *store) sweep(now time.Time) (removed []string, err error) {
	if s.retention <= 0 {
		return nil, nil
	}
	entries, rerr := os.ReadDir(s.dir)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return nil, nil
		}
		return nil, rerr
	}
	cutoff := now.UTC().Add(-s.retention)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			// Stale working dir from an interrupted recording.
			if validateID(name) == nil {
				if t, terr := idTime(name); terr == nil && t.Before(cutoff) {
					if err := os.RemoveAll(filepath.Join(s.dir, name)); err == nil {
						removed = append(removed, name)
					}
				}
			}
			continue
		}
		if !strings.HasSuffix(name, ".zip") {
			continue
		}
		id := strings.TrimSuffix(name, ".zip")
		t, terr := idTime(id)
		if terr != nil {
			// Unparseable name: fall back to mtime so it still ages out.
			info, ierr := e.Info()
			if ierr != nil {
				continue
			}
			t = info.ModTime()
		}
		if t.Before(cutoff) {
			if err := os.Remove(filepath.Join(s.dir, name)); err == nil {
				removed = append(removed, name)
			}
		}
	}
	return removed, nil
}

// idTime parses the timestamp encoded in a recording id.
func idTime(id string) (time.Time, error) {
	base := id
	if i := strings.IndexByte(id, '-'); i >= 0 {
		base = id[:i]
	}
	return time.Parse("20060102T150405Z", base)
}

// writeZip assembles the final artifact from a finished working directory.
func (s *store) writeZip(id, workDir string, m manifest) (string, error) {
	if err := validateID(id); err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return "", err
	}
	outPath, err := s.idPath(id)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(s.dir, ".building-*.zip")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(tmpName)
	}()

	zw := zip.NewWriter(tmp)
	addFile := func(name, src string) error {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: m.EndedAt})
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		return err
	}

	// Tracks first, sorted for reproducible archives.
	names := make([]string, 0, len(m.Speakers))
	for _, sp := range m.Speakers {
		names = append(names, sp.File)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := addFile("tracks/"+name, filepath.Join(workDir, name)); err != nil {
			return "", fmt.Errorf("zip %s: %w", name, err)
		}
	}

	mw, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Store, Modified: m.EndedAt})
	if err != nil {
		return "", err
	}
	enc := json.NewEncoder(mw)
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return "", err
	}
	return outPath, nil
}

// size returns the artifact size in bytes, for the dashboard and the DM step.
func (s *store) size(id string) (int64, error) {
	path, err := s.idPath(id)
	if err != nil {
		return 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
