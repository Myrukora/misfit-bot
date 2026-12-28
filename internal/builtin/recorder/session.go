package recorder

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/modules"
)

// session is one in-progress recording: the per-speaker spools plus the
// metadata that ends up in the zip manifest.
type session struct {
	id        string
	guildID   string
	channelID string
	title     string
	startedBy string
	startedAt time.Time
	workDir   string

	mu      sync.Mutex
	tracks  map[string]*speakerTrack
	stopped bool
	reason  string
	notes   []string

	// t0 is the wall-clock instant the recording began. Every track's offset is
	// measured from here, which is the ONLY clock shared across speakers.
	t0 time.Time
}

// capture is the voice.OpusFrameReceiver handed to disgo. disgo calls
// ReceiveOpusFrame from the voice UDP goroutine, so it must be non-blocking.
type capture struct {
	mod  *RecorderModule
	sess *session
	log  modules.Logger
}

// ReceiveOpusFrame is called once per received voice packet, already DAVE
// decrypted by disgo's UDP connection.
func (c *capture) ReceiveOpusFrame(userID snowflake.ID, pkt *voice.Packet) error {
	if pkt == nil || len(pkt.Opus) == 0 {
		return nil
	}
	// arrived is the local receipt time. Do NOT use pkt.Timestamp: it is an
	// RTP timestamp with a per-SSRC base and cannot be compared across
	// speakers.
	c.mod.writeFrame(c.sess, userID, pkt.Opus, pkt.Sequence, time.Now())
	return nil
}

// CleanupUser is called when a user leaves the voice channel.
func (c *capture) CleanupUser(snowflake.ID) {}

// Close is called when the receiver is torn down.
func (c *capture) Close() {}

// writeFrame routes one packet into its speaker's spool, opening it lazily on
// the speaker's first packet.
//
// The session lock is only held for map/state work. Name resolution does REST
// I/O and must happen OUTSIDE it: resolveTag could block on a Discord round
// trip while every other speaker's packet waited on the same mutex.
func (m *RecorderModule) writeFrame(sess *session, userID snowflake.ID, frame []byte, seq uint16, arrived time.Time) {
	key := userID.String()

	sess.mu.Lock()
	if sess.stopped {
		sess.mu.Unlock()
		return
	}
	track, ok := sess.tracks[key]
	sess.mu.Unlock()

	if !ok {
		// Resolve the display name before touching the lock again.
		tag := m.resolveTag(sess.guildID, key)
		file := "tracks/" + sanitizeFile(key) + ".opus"

		sess.mu.Lock()
		if sess.stopped {
			sess.mu.Unlock()
			return
		}
		if track, ok = sess.tracks[key]; ok {
			// Another packet opened it while we were resolving.
			sess.mu.Unlock()
		} else {
			w, err := newSpoolWriter(filepath.Join(sess.workDir, file))
			if err != nil {
				sess.mu.Unlock()
				m.log.Error("recorder: cannot open spool for %s: %v", tag, err)
				return
			}
			track = &speakerTrack{UserID: userID, Tag: tag, File: file, Spool: w}
			track.Spool.t0 = arrived.Sub(sess.t0)
			sess.tracks[key] = track
			sess.mu.Unlock()
		}
	}

	if err := track.Spool.write(frame, seq, arrived); err != nil {
		m.log.Error("recorder: spool write failed for %s: %v", track.Tag, err)
	}
}

// resolveTag returns a stable display name, cached so this is one REST lookup
// per speaker per recording rather than one per packet.
func (m *RecorderModule) resolveTag(guildID, userID string) string {
	m.tagMu.Lock()
	if tag, ok := m.tags[userID]; ok {
		m.tagMu.Unlock()
		return tag
	}
	m.tagMu.Unlock()

	tag := userID
	if m.ctx != nil && m.ctx.Rest != nil {
		gid, gerr := parseSnowflake(guildID)
		uid, uerr := parseSnowflake(userID)
		if gerr == nil && uerr == nil {
			if member, err := m.ctx.Rest.GetMember(gid, uid); err == nil {
				if member.User.GlobalName != nil && *member.User.GlobalName != "" {
					tag = *member.User.GlobalName
				} else if member.User.Username != "" {
					tag = member.User.Username
				}
			}
		}
	}
	m.tagMu.Lock()
	m.tags[userID] = tag
	m.tagMu.Unlock()
	return tag
}

// closeAllSpools flushes every track and returns the manifest entries.
func (s *session) closeAllSpools() []manifestTrack {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true

	keys := make([]string, 0, len(s.tracks))
	for k := range s.tracks {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]manifestTrack, 0, len(keys))
	for _, k := range keys {
		t := s.tracks[k]
		frames, bytes, dur, offset := t.Spool.stats()
		dropped := t.Spool.droppedFrames()
		_ = t.Spool.close()
		if frames == 0 {
			_ = os.Remove(filepath.Join(s.workDir, t.File))
			continue
		}
		out = append(out, manifestTrack{
			UserID:    t.UserID.String(),
			Tag:       t.Tag,
			File:      filepath.Base(t.File),
			Frames:    frames,
			Bytes:     bytes,
			Dropped:   dropped,
			DurationS: dur.Seconds(),
			T0Offset:  offset.Seconds(),
		})
	}
	return out
}

// memberCount returns how many distinct speakers have produced audio.
func (s *session) memberCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tracks)
}

// addNote records an operator-facing caveat (e.g. "ffmpeg missing").
func (s *session) addNote(note string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notes = append(s.notes, note)
}

func sanitizeFile(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// titleFor builds a human title for a recording.
func titleFor(channelName string, at time.Time) string {
	if channelName == "" {
		channelName = "voice"
	}
	return fmt.Sprintf("%s %s", channelName, at.Format("2006-01-02 15:04"))
}
