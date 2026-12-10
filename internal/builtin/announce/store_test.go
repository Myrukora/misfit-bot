package announce

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/internal/securefile"
	"github.com/misfit/bot/modules"
)

const (
	testGuild = "111111111111111111"
	testMsgID = "555555555555555555"
)

func sampleRec(gid, body string) modules.AnnounceRecord {
	return modules.AnnounceRecord{
		GuildID:    gid,
		ChannelID:  "222222222222222222",
		TargetID:   "333333333333333333",
		AuthorID:   "444444444444444444",
		AuthorName: "Sam",
		Timestamp:  "2026-12-10T12:00:00Z",
		MessageIDs: []string{testMsgID},
		Body:       body,
	}
}

func TestHistoryStoreRoundTrip(t *testing.T) {
	s, err := openHistoryStore(t.TempDir(), nil) // nil key = plaintext (tests)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.record(sampleRec(testGuild, "first")); err != nil {
		t.Fatalf("record first: %v", err)
	}
	if err := s.record(sampleRec(testGuild, "second")); err != nil {
		t.Fatalf("record second: %v", err)
	}
	recs, err := s.list(testGuild)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("len = %d, want 2", len(recs))
	}
	// Newest first.
	if recs[0].Body != "second" || recs[1].Body != "first" {
		t.Errorf("order = [%s %s], want newest first", recs[0].Body, recs[1].Body)
	}
	if recs[0].ID != 2 || recs[1].ID != 1 {
		t.Errorf("IDs = %d,%d, want 2,1", recs[0].ID, recs[1].ID)
	}
	// Plaintext at rest with a nil key.
	raw, err := os.ReadFile(filepath.Join(s.dir, testGuild+".json"))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if securefile.IsEncrypted(raw) {
		t.Error("nil-key store should leave history plaintext")
	}
	// Empty guilds are empty histories, not errors.
	recs, err = s.list("999999999999999999")
	if err != nil || len(recs) != 0 {
		t.Errorf("unknown guild: recs=%v err=%v, want empty", recs, err)
	}
}

func TestHistoryStorePersistsAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := openHistoryStore(dir, nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.record(sampleRec(testGuild, "kept")); err != nil {
		t.Fatalf("record: %v", err)
	}
	// A fresh store (cold cache) must read the same file.
	s2, err := openHistoryStore(dir, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	recs, err := s2.list(testGuild)
	if err != nil {
		t.Fatalf("list after reopen: %v", err)
	}
	if len(recs) != 1 || recs[0].Body != "kept" {
		t.Errorf("recs = %+v, want the persisted record", recs)
	}
}

func TestHistoryStoreCapTrimsOldest(t *testing.T) {
	s, err := openHistoryStore(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	total := maxHistoryRecordsPerGuild + 5
	for i := 0; i < total; i++ {
		if err := s.record(sampleRec(testGuild, fmt.Sprint(i))); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	recs, err := s.list(testGuild)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(recs) != maxHistoryRecordsPerGuild {
		t.Fatalf("len = %d, want cap %d", len(recs), maxHistoryRecordsPerGuild)
	}
	if recs[0].Body != fmt.Sprint(total-1) {
		t.Errorf("newest = %s, want %s", recs[0].Body, fmt.Sprint(total-1))
	}
	if recs[0].ID != total {
		t.Errorf("newest ID = %d, want %d", recs[0].ID, total)
	}
	// The five oldest were dropped; the retained oldest is record 5.
	if recs[len(recs)-1].Body != "5" {
		t.Errorf("oldest retained = %s, want 5", recs[len(recs)-1].Body)
	}
}

func TestHistoryStoreEncryptedAtRest(t *testing.T) {
	key, err := securefile.GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	dir := t.TempDir()
	s, err := openHistoryStore(dir, key)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.record(sampleRec(testGuild, "secret body")); err != nil {
		t.Fatalf("record: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, testGuild+".json"))
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if !securefile.IsEncrypted(raw) {
		t.Fatal("history file is not encrypted at rest")
	}
	// Round-trips through the same key, including a cold-cache store.
	s2, _ := openHistoryStore(dir, key)
	recs, err := s2.list(testGuild)
	if err != nil {
		t.Fatalf("list with key: %v", err)
	}
	if len(recs) != 1 || recs[0].Body != "secret body" {
		t.Errorf("recs = %+v, want the record back", recs)
	}
	// A store without the key must refuse, not serve garbage.
	s3, _ := openHistoryStore(dir, nil)
	if _, err := s3.list(testGuild); err == nil {
		t.Error("keyless store read an encrypted history file")
	}
}

func TestHistoryStoreMigratesPlaintext(t *testing.T) {
	key, err := securefile.GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	dir := t.TempDir()
	// A legacy plaintext file, as written before the key existed.
	legacy := historyFile{NextID: 2, Records: []modules.AnnounceRecord{sampleRec(testGuild, "legacy")}}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, testGuild+".json"), raw, 0o600); err != nil {
		t.Fatalf("plant legacy file: %v", err)
	}
	res, err := securefile.Migrate(dir, key, 0)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if res.Encrypted != 1 {
		t.Errorf("migrate encrypted %d files, want 1", res.Encrypted)
	}
	// The migrated file is ciphertext and still readable.
	raw2, err := os.ReadFile(filepath.Join(dir, testGuild+".json"))
	if err != nil {
		t.Fatalf("read migrated file: %v", err)
	}
	if !securefile.IsEncrypted(raw2) {
		t.Fatal("migrated file is not encrypted")
	}
	s, _ := openHistoryStore(dir, key)
	recs, err := s.list(testGuild)
	if err != nil {
		t.Fatalf("list migrated: %v", err)
	}
	if len(recs) != 1 || recs[0].Body != "legacy" {
		t.Errorf("recs = %+v, want the legacy record back", recs)
	}
	// Migrate is idempotent: already-encrypted files are skipped.
	res2, err := securefile.Migrate(dir, key, 0)
	if err != nil {
		t.Fatalf("re-migrate: %v", err)
	}
	if res2.Encrypted != 0 || res2.Skipped != 1 {
		t.Errorf("re-migrate: encrypted=%d skipped=%d, want 0/1", res2.Encrypted, res2.Skipped)
	}
}

func TestHistoryStoreRejectsInvalidGuild(t *testing.T) {
	s, err := openHistoryStore(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, bad := range []string{"", "0", "null", "../etc", "12a", " 1", "1 "} {
		if err := s.record(sampleRec(bad, "x")); err == nil {
			t.Errorf("record(%q) accepted an invalid guild id", bad)
		}
		if _, err := s.list(bad); err == nil {
			t.Errorf("list(%q) accepted an invalid guild id", bad)
		}
	}
}

func TestRecordHistoryNilStoreNoPanic(t *testing.T) {
	m := &AnnounceModule{} // store never provisioned
	d := &draft{
		guildID: testGuild, channelID: "222222222222222222", targetID: "333333333333333333",
		authorID: "444444444444444444", authorName: "Sam", content: "hello",
	}
	m.recordHistory(d, snowflake.MustParse(testMsgID), false) // must not panic
}
