package recorder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateIDAcceptsGeneratedShapes(t *testing.T) {
	good := []string{
		"20261227T180411Z",
		"20261227T180411Z-1",
		"20261227T180411Z-12",
	}
	for _, id := range good {
		if err := validateID(id); err != nil {
			t.Fatalf("validateID(%q) = %v, want nil", id, err)
		}
	}
}

// A recording id arrives from an HTTP path segment. Anything that is not exactly
// the shape this store generates must be refused BEFORE it reaches the
// filesystem, or it becomes path traversal.
func TestValidateIDRejectsTraversalAndGarbage(t *testing.T) {
	bad := []string{
		"",
		"..",
		".",
		"../../etc/passwd",
		"20261227T180411Z/../../etc/passwd",
		"/etc/passwd",
		"20261227T180411Z\x00",
		"notatimestamp",
		"20261227T180411Z-",
		"20261227T180411Z-1x",
		"2026-12-27",
		strings.Repeat("a", 41),
	}
	for _, id := range bad {
		if err := validateID(id); err == nil {
			t.Fatalf("validateID(%q) = nil, want an error", id)
		}
	}
}

func TestIDPathStaysUnderTheStoreDir(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)

	got, err := s.idPath("20261227T180411Z")
	if err != nil {
		t.Fatalf("idPath: %v", err)
	}
	if filepath.Dir(got) != dir {
		t.Fatalf("idPath landed outside the store dir: %q", got)
	}
	if _, err := s.idPath("../escape"); err == nil {
		t.Fatal("idPath accepted a traversal id")
	}
}

// Retention must delete exactly the expired recordings and keep everything
// inside the window. Ages are anchored to time.Now() so the test cannot rot
// into a failure months from now.
func TestSweepRemovesOnlyExpired(t *testing.T) {
	dir := t.TempDir()
	retention := 30 * 24 * time.Hour
	s := newStore(dir, retention)
	now := time.Now().UTC()

	mk := func(at time.Time) string {
		id := at.Format("20060102T150405Z")
		path := filepath.Join(dir, id+".zip")
		if err := os.WriteFile(path, []byte("zip"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
		return id
	}

	expired := mk(now.Add(-31 * 24 * time.Hour))
	justExpired := mk(now.Add(-30*24*time.Hour - time.Minute))
	fresh := mk(now.Add(-1 * time.Hour))
	edges := mk(now.Add(-29 * 24 * time.Hour))

	removed, err := s.sweep(now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}

	gone := map[string]bool{}
	for _, name := range removed {
		gone[strings.TrimSuffix(name, ".zip")] = true
	}
	if !gone[expired] {
		t.Errorf("31-day-old recording was not removed")
	}
	if !gone[justExpired] {
		t.Errorf("recording just past retention was not removed")
	}
	for _, keep := range []string{fresh, edges} {
		if gone[keep] {
			t.Errorf("recording inside retention (%s) was removed", keep)
		}
		if _, err := os.Stat(filepath.Join(dir, keep+".zip")); err != nil {
			t.Errorf("recording inside retention (%s) is gone from disk: %v", keep, err)
		}
	}
}

func TestSweepRemovesStaleWorkingDirs(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)
	now := time.Now().UTC()

	oldID := now.Add(-40 * 24 * time.Hour).Format("20060102T150405Z")
	stale := filepath.Join(dir, oldID, "tracks")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatalf("seed working dir: %v", err)
	}

	if _, err := s.sweep(now); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, oldID)); !os.IsNotExist(err) {
		t.Fatalf("stale working dir survived the sweep (err=%v)", err)
	}
}

// A zero retention means "never delete" rather than "delete everything", which
// is the dangerous misreading.
func TestSweepWithZeroRetentionIsANoOp(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 0)
	now := time.Now().UTC()
	id := now.Add(-900 * 24 * time.Hour).Format("20060102T150405Z")
	path := filepath.Join(dir, id+".zip")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := s.sweep(now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("retention 0 removed %v, want nothing", removed)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file removed despite retention 0: %v", err)
	}
}

func TestNewIDDisambiguatesSameSecond(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)
	now := time.Now().UTC()

	first := s.newID(now)
	// Occupy it, then ask again for the same instant.
	if err := os.WriteFile(filepath.Join(dir, first+".zip"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := s.newID(now)
	if first == second {
		t.Fatalf("newID returned the same id twice: %q", first)
	}
	if err := validateID(second); err != nil {
		t.Fatalf("disambiguated id %q is invalid: %v", second, err)
	}
}
