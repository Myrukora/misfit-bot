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

// errRecordingNotFound is returned for a missing archive, a corrupt archive and
// an archive owned by another guild. The three cases must be indistinguishable
// to the caller: reporting them apart turns the endpoint into an id oracle.
var errRecordingNotFound = errors.New("recording not found")

// authorizeArchive proves that an archive exists AND belongs to guildID before
// a single byte leaves the disk.
//
// This check must fail CLOSED. An earlier version only rejected a readable
// manifest that named a different guild, which meant a missing, truncated or
// guild-less manifest sailed straight through: any staff member who guessed a
// recording id could download or delete another server's archive.
func (m *RecorderModule) authorizeArchive(guildID, id string) (manifest, error) {
	if m.store == nil {
		return manifest{}, errRecordingNotFound
	}
	if err := validateGuildID(guildID); err != nil {
		return manifest{}, fmt.Errorf("invalid request: %w", err)
	}
	mf, err := m.store.readManifest(id)
	if err != nil {
		if m.log != nil {
			m.log.Warn("recorder: refusing archive %s for guild %s: manifest unreadable: %v", id, guildID, err)
		}
		return manifest{}, errRecordingNotFound
	}
	if mf.GuildID == "" || mf.GuildID != guildID {
		return manifest{}, errRecordingNotFound
	}
	return mf, nil
}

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
	// Authorization (which validates the id) runs before the path is resolved.
	if _, err := m.authorizeArchive(guildID, id); err != nil {
		return nil, 0, err
	}
	// The id is validated again inside idPath; it never reaches the filesystem
	// before that check.
	path, err := m.store.idPath(id)
	if err != nil {
		return nil, 0, err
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

// RecorderDelete removes one archive. An archive whose manifest cannot be read
// is not deletable from the dashboard: there is no way to prove who owns it.
// The retention sweep still ages those out.
func (m *RecorderModule) RecorderDelete(guildID, id string) error {
	if _, err := m.authorizeArchive(guildID, id); err != nil {
		return err
	}
	return m.store.delete(id)
}
