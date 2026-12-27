package recorder

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestModule builds a module with a store rooted in a temp dir. No voice, no
// REST: these tests only touch the parts that must never regress.
func newTestModule(t *testing.T, retention time.Duration) *RecorderModule {
	t.Helper()
	dir := t.TempDir()
	return &RecorderModule{
		store:       newStore(filepath.Join(dir, "recordings"), retention),
		sessions:    make(map[string]*session),
		emptySince:  make(map[string]time.Time),
		emptyTimers: make(map[string]*time.Timer),
		tags:        make(map[string]string),
	}
}

const (
	ownerGuild = "123456789012345678"
	otherGuild = "987654321098765432"
)

// seedArchive writes a finished archive owned by guildID.
func seedArchive(t *testing.T, m *RecorderModule, at time.Time, guildID string) string {
	t.Helper()
	id := m.store.newID(at)
	if err := os.MkdirAll(m.store.dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	mf := manifest{
		ID:        id,
		GuildID:   guildID,
		Title:     "test",
		StartedAt: at,
		EndedAt:   at.Add(time.Minute),
	}
	if _, err := m.store.writeZip(id, t.TempDir(), mf); err != nil {
		t.Fatalf("writeZip: %v", err)
	}
	return id
}

// An archive whose manifest is missing must NOT be downloadable or deletable:
// with no manifest there is no way to prove which guild owns it.
func TestArchiveWithoutManifestIsRefused(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	if err := os.MkdirAll(m.store.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := "20260101T120000Z"
	if err := os.WriteFile(filepath.Join(m.store.dir, id+".zip"), []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := m.RecorderOpen(ownerGuild, id); err == nil {
		t.Error("RecorderOpen accepted an archive with no readable manifest")
	}
	if err := m.RecorderDelete(ownerGuild, id); err == nil {
		t.Error("RecorderDelete accepted an archive with no readable manifest")
	}
	if _, err := os.Stat(filepath.Join(m.store.dir, id+".zip")); err != nil {
		t.Errorf("the refused delete removed the file anyway: %v", err)
	}
}

// A guild-less manifest must be refused too: an empty GuildID is not a wildcard.
func TestArchiveWithEmptyGuildIsRefused(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	id := seedArchive(t, m, time.Now().UTC().Add(-time.Hour), "")

	if _, _, err := m.RecorderOpen(ownerGuild, id); err == nil {
		t.Error("RecorderOpen accepted an archive whose manifest names no guild")
	}
	if err := m.RecorderDelete(ownerGuild, id); err == nil {
		t.Error("RecorderDelete accepted an archive whose manifest names no guild")
	}
}

// Cross-guild access must fail for both operations.
func TestArchiveFromAnotherGuildIsRefused(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	id := seedArchive(t, m, time.Now().UTC().Add(-time.Hour), otherGuild)

	if _, _, err := m.RecorderOpen(ownerGuild, id); err == nil {
		t.Error("RecorderOpen let guild A read guild B's archive")
	}
	if err := m.RecorderDelete(ownerGuild, id); err == nil {
		t.Error("RecorderDelete let guild A delete guild B's archive")
	}
	if _, err := os.Stat(filepath.Join(m.store.dir, id+".zip")); err != nil {
		t.Errorf("cross-guild delete removed the archive: %v", err)
	}
}

// The owner must still be able to read and delete its own archive.
func TestArchiveOwnerCanOpenAndDelete(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	id := seedArchive(t, m, time.Now().UTC().Add(-time.Hour), ownerGuild)

	rc, size, err := m.RecorderOpen(ownerGuild, id)
	if err != nil {
		t.Fatalf("owner could not open its own archive: %v", err)
	}
	if size <= 0 {
		t.Errorf("size = %d, want > 0", size)
	}
	rc.Close()

	if err := m.RecorderDelete(ownerGuild, id); err != nil {
		t.Fatalf("owner could not delete its own archive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.store.dir, id+".zip")); !os.IsNotExist(err) {
		t.Errorf("archive survived an owner delete (err=%v)", err)
	}
}

// The list must never leak another guild's recordings.
func TestListIsScopedToTheGuild(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	mine := seedArchive(t, m, time.Now().UTC().Add(-time.Hour), ownerGuild)
	theirs := seedArchive(t, m, time.Now().UTC().Add(-2*time.Hour), otherGuild)

	got := m.RecorderList(ownerGuild)
	if len(got) != 1 || got[0].ID != mine {
		t.Fatalf("list = %+v, want exactly %s", got, mine)
	}
	for _, r := range got {
		if r.ID == theirs {
			t.Fatalf("list leaked another guild's recording %s", theirs)
		}
	}
}
