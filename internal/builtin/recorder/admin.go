package recorder

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/misfit/bot/modules"
)

// The recorder implements modules.RecorderAdmin so the dashboard can list,
// download and delete archives without importing this package.

var _ modules.RecorderAdmin = (*RecorderModule)(nil)

// RecorderList returns this guild's recordings, newest first.
func (m *RecorderModule) RecorderList(guildID string) []modules.RecordingInfo {
	if m.store == nil || validateGuildID(guildID) != nil {
		return nil
	}
	all, err := m.store.list()
	if err != nil {
		if m.log != nil {
			m.log.Error("recorder: list recordings: %v", err)
		}
		return nil
	}
	out := make([]modules.RecordingInfo, 0, len(all))
	for _, mf := range all {
		// A recording belongs to the guild that made it. Archives with no
		// readable manifest are surfaced to nobody rather than guessed at.
		if mf.GuildID != guildID {
			continue
		}
		people := make([]modules.RecordingPerson, 0, len(mf.Speakers))
		for _, sp := range mf.Speakers {
			people = append(people, modules.RecordingPerson{
				UserID:   sp.UserID,
				Tag:      sp.Tag,
				Duration: sp.DurationS,
			})
		}
		size, _ := m.store.size(mf.ID)
		out = append(out, modules.RecordingInfo{
			ID:        mf.ID,
			Title:     mf.Title,
			ChannelID: mf.ChannelID,
			StartedAt: mf.StartedAt.UTC().Format(time.RFC3339),
			EndedAt:   mf.EndedAt.UTC().Format(time.RFC3339),
			StartedBy: mf.StartedBy,
			Speakers:  people,
			Reason:    mf.Reason,
			SizeBytes: size,
			Notes:     mf.Notes,
		})
	}
	return out
}

// RecorderOpen returns a seekable reader over the finished archive.
func (m *RecorderModule) RecorderOpen(guildID, id string) (modules.ReadSeekCloser, int64, error) {
	if m.store == nil || validateGuildID(guildID) != nil {
		return nil, 0, errors.New("invalid request")
	}
	// The id is validated inside idPath; it never reaches the filesystem before
	// that check.
	path, err := m.store.idPath(id)
	if err != nil {
		return nil, 0, err
	}
	// Ownership check: the manifest must name this guild. Without it, a staff
	// member of guild A could download guild B's archive by guessing an id.
	mf, merr := m.store.readManifest(id)
	if merr == nil && mf.GuildID != "" && mf.GuildID != guildID {
		return nil, 0, fmt.Errorf("recording not found")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// RecorderDelete removes one archive.
func (m *RecorderModule) RecorderDelete(guildID, id string) error {
	if m.store == nil || validateGuildID(guildID) != nil {
		return errors.New("invalid request")
	}
	mf, merr := m.store.readManifest(id)
	if merr == nil && mf.GuildID != "" && mf.GuildID != guildID {
		return fmt.Errorf("recording not found")
	}
	return m.store.delete(id)
}
