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

	removed, err := s.sweep(now, nil)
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

	if _, err := s.sweep(now, nil); err != nil {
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

	removed, err := s.sweep(now, nil)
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

// seedRecording writes a finished archive whose manifest names guildID, so a
// sweep can resolve that guild's retention window the way production does.
func seedRecording(t *testing.T, s *store, at time.Time, guildID string) string {
	t.Helper()
	id := s.newID(at)
	work := filepath.Join(s.dir, id)
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatalf("seed work dir: %v", err)
	}
	// writeZip reads each speaker's file from the work dir root and stores it
	// under tracks/ inside the archive.
	track := filepath.Join(work, "1.opus")
	if err := os.WriteFile(track, []byte("opusdata"), 0o644); err != nil {
		t.Fatalf("seed track: %v", err)
	}
	m := manifest{
		ID:        id,
		GuildID:   guildID,
		StartedAt: at,
		EndedAt:   at.Add(time.Minute),
		Speakers:  []manifestTrack{{UserID: "1", File: "1.opus", Frames: 1, Bytes: 8}},
	}
	if _, err := s.writeZip(id, work, m); err != nil {
		t.Fatalf("seed zip: %v", err)
	}
	_ = os.RemoveAll(work)
	return id
}

// The bug this covers: retention_days is per-guild, but the sweeper runs with no
// guild context. Before the fix it resolved the window against an empty guild id,
// which failed validation and silently fell back to 30 days forever — so the
// dashboard setting was stored, echoed back, and never applied.
func TestSweepHonoursPerGuildRetention(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)
	now := time.Now().UTC()

	shortGuild := "123456789012345678" // 7-day retention
	longGuild := "987654321098765432"  // 365-day retention

	// Both recordings are 40 days old: expired for the 7-day guild, alive for
	// the 365-day one. A single sweep must treat them differently.
	expiredID := seedRecording(t, s, now.Add(-40*24*time.Hour), shortGuild)
	keptID := seedRecording(t, s, now.Add(-40*24*time.Hour), longGuild)

	resolve := func(guildID string) time.Duration {
		switch guildID {
		case shortGuild:
			return 7 * 24 * time.Hour
		case longGuild:
			return 365 * 24 * time.Hour
		}
		return 30 * 24 * time.Hour
	}

	removed, err := s.sweep(now, resolve)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	gone := map[string]bool{}
	for _, name := range removed {
		gone[strings.TrimSuffix(name, ".zip")] = true
	}

	if !gone[expiredID] {
		t.Errorf("40-day-old recording in a 7-day guild survived")
	}
	if gone[keptID] {
		t.Errorf("40-day-old recording in a 365-day guild was removed")
	}
	if _, err := os.Stat(filepath.Join(dir, expiredID+".zip")); !os.IsNotExist(err) {
		t.Errorf("expired recording still on disk (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, keptID+".zip")); err != nil {
		t.Errorf("kept recording is gone from disk: %v", err)
	}
}

// A guild configured to keep recordings forever must never have them deleted,
// even when the default window would long since have expired them. Reading a
// non-positive window as "expire now" would wipe the archive.
func TestSweepKeepForeverIsNotDeleteEverything(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)
	now := time.Now().UTC()

	keepGuild := "111111111111111111"
	id := seedRecording(t, s, now.Add(-800*24*time.Hour), keepGuild)

	removed, err := s.sweep(now, func(string) time.Duration { return 0 })
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("keep-forever guild had %v removed", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".zip")); err != nil {
		t.Fatalf("keep-forever recording was deleted: %v", err)
	}
}

// An archive whose manifest cannot be read has no guild, so the default window
// must still apply rather than the file living forever.
func TestSweepUnreadableManifestFallsBackToDefault(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)
	now := time.Now().UTC()

	id := now.Add(-400 * 24 * time.Hour).Format("20060102T150405Z")
	if err := os.WriteFile(filepath.Join(dir, id+".zip"), []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := s.sweep(now, func(string) time.Duration { return 365 * 24 * time.Hour })
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(removed) != 1 || strings.TrimSuffix(removed[0], ".zip") != id {
		t.Fatalf("unreadable archive did not fall back to the default window: %v", removed)
	}
}
