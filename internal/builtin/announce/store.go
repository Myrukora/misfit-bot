package announce

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/internal/securefile"
	"github.com/misfit/bot/modules"
)

// dataKeyFile is the shared per-module encryption key name, the same file
// moderation and tickets provision under the bot data dir.
const dataKeyFile = "data.key"

// historyDirName is the per-guild record directory inside the data dir.
const historyDirName = "announce-history"

// maxHistoryRecordsPerGuild bounds disk/memory growth: the oldest records
// are dropped once a guild exceeds it (plan section 7: bounded recent-N).
const maxHistoryRecordsPerGuild = 200

type historyFile struct {
	NextID  int                      `json:"next_id"`
	Records []modules.AnnounceRecord `json:"records"`
}

// historyStore is the securefile-backed recent-sends store (plan Task 15):
// one encrypted JSON file per guild, an in-memory cache, and the same
// save-then-cache discipline as the moderation case store.
type historyStore struct {
	mu    sync.Mutex
	dir   string
	key   *securefile.Key
	cache map[string]*historyFile
}

func openHistoryStore(dir string, key *securefile.Key) (*historyStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create announce history dir: %w", err)
	}
	return &historyStore{dir: dir, key: key, cache: map[string]*historyFile{}}, nil
}

// validGuildIDStrict is the store's own guild-id gate: real snowflakes only.
// The dashboard validates before the store call too; this is defense in
// depth because the file name is built from the id.
func validGuildIDStrict(guildID string) bool {
	id, err := snowflake.Parse(guildID)
	return err == nil && id != 0 && id.String() == guildID
}

func (s *historyStore) path(guildID string) (string, error) {
	if !validGuildIDStrict(guildID) {
		return "", fmt.Errorf("invalid guild id")
	}
	return filepath.Join(s.dir, guildID+".json"), nil
}

// loadLocked requires s.mu. A missing file is an empty store.
func (s *historyStore) loadLocked(guildID string) (*historyFile, error) {
	if f, ok := s.cache[guildID]; ok {
		return f, nil
	}
	path, err := s.path(guildID)
	if err != nil {
		return nil, err
	}
	f := &historyFile{NextID: 1}
	raw, err := os.ReadFile(path)
	if err == nil {
		plain, derr := s.key.Open(raw)
		if derr != nil {
			return nil, fmt.Errorf("decrypt announce history for guild %s: %w", guildID, derr)
		}
		if err := json.Unmarshal(plain, f); err != nil {
			return nil, fmt.Errorf("corrupt announce history for guild %s: %w", guildID, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read announce history: %w", err)
	}
	if f.NextID < 1 {
		f.NextID = 1
	}
	s.cache[guildID] = f
	return f, nil
}

// saveLocked requires s.mu. Seal before writing: history files carry
// message content.
func (s *historyStore) saveLocked(guildID string, f *historyFile) error {
	path, err := s.path(guildID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("encode announce history: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, s.key.Seal(raw), 0o600); err != nil {
		return fmt.Errorf("write announce history: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("save announce history: %w", err)
	}
	return nil
}

// record appends one send, assigning its per-guild ID. The cache is replaced
// only after the file write succeeds, so a failed save cannot leave an
// unpersisted record (or a consumed ID) in memory.
func (s *historyStore) record(rec modules.AnnounceRecord) error {
	if !validGuildIDStrict(rec.GuildID) {
		return fmt.Errorf("invalid guild id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked(rec.GuildID)
	if err != nil {
		return err
	}
	rec.ID = f.NextID
	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	next := historyFile{NextID: f.NextID + 1}
	next.Records = make([]modules.AnnounceRecord, 0, len(f.Records)+1)
	next.Records = append(next.Records, f.Records...)
	next.Records = append(next.Records, rec)
	if over := len(next.Records) - maxHistoryRecordsPerGuild; over > 0 {
		next.Records = next.Records[over:]
	}
	if err := s.saveLocked(rec.GuildID, &next); err != nil {
		return err
	}
	*f = next
	return nil
}

// list returns the guild's records, newest first.
func (s *historyStore) list(guildID string) ([]modules.AnnounceRecord, error) {
	if !validGuildIDStrict(guildID) {
		return nil, fmt.Errorf("invalid guild id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked(guildID)
	if err != nil {
		return nil, err
	}
	out := make([]modules.AnnounceRecord, 0, len(f.Records))
	for i := len(f.Records) - 1; i >= 0; i-- {
		out = append(out, f.Records[i])
	}
	return out, nil
}

// recordHistory appends the send to the history store (plan section 7).
// Best effort: a store failure journals but never fails the announcement,
// which already went out.
func (m *AnnounceModule) recordHistory(d *draft, sentID snowflake.ID, everyoneFired bool) {
	m.mu.RLock()
	store := m.store
	ctx := m.ctx
	m.mu.RUnlock()
	if store == nil {
		return
	}
	// Freeze mention names at send time while the cache is warm; the
	// dashboard fills in anything this could not resolve later.
	var lookup modules.MentionLookup
	if ctx != nil && ctx.Rest != nil {
		lookup = newRestMentionResolver(ctx.Rest, d.guildID)
	}
	rec := modules.AnnounceRecord{
		GuildID:     d.guildID,
		ChannelID:   d.channelID,
		TargetID:    d.targetID,
		AuthorID:    d.authorID,
		AuthorName:  d.authorName,
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		MessageIDs:  []string{sentID.String()},
		Body:        truncateRunes(d.content, auditBodyLimit),
		BodyDisplay: truncateRunes(modules.ResolveMentions(d.content, d.guildID, lookup), auditBodyLimit),
		Everyone:    everyoneFired,
	}
	if err := store.record(rec); err != nil {
		m.journal("history-record-failed", d, sentID.String(), everyoneFired)
	}
}
