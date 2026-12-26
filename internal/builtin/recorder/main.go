package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

// ModuleName is the catalog name used by enabled_modules, /modules and the
// dashboard guild subtree.
const ModuleName = "recorder"

// RecorderModule records per-speaker audio from a Discord voice channel.
//
// It exists because the meeting-notes pipeline needs one clean audio track per
// participant. Discord delivers voice as per-SSRC Opus streams, so keeping a
// file per speaker is both cheaper and better than mixing and re-diarizing:
// nobody is ever blended together, and an interruption cannot damage anyone's
// audio. Downstream, "who said what" is free.
type RecorderModule struct {
	ctx   *modules.Context
	log   modules.Logger
	store *store

	mu       sync.Mutex
	sessions map[string]*session // guildID -> active recording

	tagMu sync.Mutex
	tags  map[string]string

	// emptySince tracks when a recording's channel last became empty, so a
	// brief reconnect does not end a meeting.
	emptySince map[string]time.Time

	stopCh   chan struct{}
	stopOnce sync.Once
}

// New returns the module. Registration goes through modules.RegisterBuiltins.
func New() modules.Module { return &RecorderModule{} }

func (m *RecorderModule) Name() string    { return ModuleName }
func (m *RecorderModule) Version() string { return "1.0.0" }
func (m *RecorderModule) Author() string  { return "Misfit" }
func (m *RecorderModule) Description() string {
	return "Records voice channels as one track per speaker."
}
func (m *RecorderModule) Dependencies() []string { return nil }

// OnLoad wires storage, event hooks and the retention sweeper.
func (m *RecorderModule) OnLoad(ctx *modules.Context) error {
	m.ctx = ctx
	m.log = ctx.Logger
	m.sessions = make(map[string]*session)
	m.emptySince = make(map[string]time.Time)
	m.tags = make(map[string]string)
	m.store = newStore(filepath.Join(ctx.DataDir, "recordings"), defaultRetentionDays*24*time.Hour)
	m.stopCh = make(chan struct{})

	if err := os.MkdirAll(filepath.Join(ctx.DataDir, "recordings"), 0o755); err != nil {
		return fmt.Errorf("recorder: create recordings dir: %w", err)
	}

	if ctx.Events != nil {
		ctx.Events.AddVoiceStateUpdate(m.onVoiceStateUpdate)
	}

	m.sweep()
	go m.sweepLoop()
	return nil
}

// OnUnload stops the sweeper and finalizes any recording still running so a
// restart does not silently discard audio.
func (m *RecorderModule) OnUnload() error {
	m.stopOnce.Do(func() { close(m.stopCh) })

	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	for gid := range m.sessions {
		ids = append(ids, gid)
	}
	m.mu.Unlock()

	for _, gid := range ids {
		if _, err := m.Stop(context.Background(), gid, "shutdown"); err != nil {
			m.log.Error("recorder: finalize on unload failed for guild %s: %v", gid, err)
		}
	}
	return nil
}

// sweepLoop runs the retention sweep hourly.
func (m *RecorderModule) sweepLoop() {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-t.C:
			m.sweep()
		}
	}
}

// sweepRetention resolves the retention window for one guild. It is passed to
// the store so a single sweep can honour a different window per server: the
// background sweeper has no guild of its own, but every archive names the guild
// it came from, so the per-guild setting is read back out of the manifest.
func (m *RecorderModule) sweepRetention(guildID string) time.Duration {
	if guildID == "" {
		return time.Duration(defaultRetentionDays) * 24 * time.Hour
	}
	return time.Duration(m.retentionDays(guildID)) * 24 * time.Hour
}

func (m *RecorderModule) sweep() {
	removed, err := m.store.sweep(time.Now(), m.sweepRetention)
	if err != nil {
		m.log.Error("recorder: retention sweep: %v", err)
		return
	}
	if len(removed) > 0 {
		m.log.Info("recorder: retention sweep removed %d recording(s): %v", len(removed), removed)
	}
}

// ── voice connection ──────────────────────────────────────────────────────

// Join connects the bot to a voice channel without recording. It is a plain
// command on purpose: the connection is shared with music playback, so any
// staff member who can use the music commands must be able to move the bot.
func (m *RecorderModule) Join(guildID, channelID string) error {
	if m.ctx == nil || m.ctx.VoiceManager == nil {
		return errors.New("voice is unavailable")
	}
	return m.ctx.VoiceManager.JoinVoice(guildID, channelID)
}

// Leave disconnects. It refuses while a recording is in progress so a stray
// /recorder leave cannot silently discard a meeting.
func (m *RecorderModule) Leave(guildID string) error {
	m.mu.Lock()
	_, recording := m.sessions[guildID]
	m.mu.Unlock()
	if recording {
		return errors.New("a recording is in progress; stop it first")
	}
	if m.ctx == nil || m.ctx.VoiceManager == nil {
		return errors.New("voice is unavailable")
	}
	return m.ctx.VoiceManager.LeaveVoice(guildID)
}

// Start joins the channel and begins capturing one track per speaker.
func (m *RecorderModule) Start(ctx context.Context, guildID, channelID, startedBy, channelName string) (*session, error) {
	if m.ctx == nil || m.ctx.VoiceManager == nil {
		return nil, errors.New("voice is unavailable")
	}
	if !m.enabled(guildID) {
		return nil, errors.New("recording is disabled on this server")
	}
	m.mu.Lock()
	if existing, ok := m.sessions[guildID]; ok {
		m.mu.Unlock()
		return existing, fmt.Errorf("already recording (started by %s)", existing.startedBy)
	}
	m.mu.Unlock()

	now := time.Now().UTC()
	id := m.store.newID(now)
	workDir := filepath.Join(m.ctx.DataDir, "recordings", id)
	if err := os.MkdirAll(filepath.Join(workDir, "tracks"), 0o755); err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}

	sess := &session{
		id:        id,
		guildID:   guildID,
		channelID: channelID,
		title:     titleFor(channelName, now),
		startedBy: startedBy,
		startedAt: now,
		workDir:   workDir,
		tracks:    make(map[string]*speakerTrack),
		t0:        time.Now(),
	}

	if err := m.ctx.VoiceManager.JoinVoice(guildID, channelID); err != nil {
		_ = os.RemoveAll(workDir)
		return nil, fmt.Errorf("join voice: %w", err)
	}

	conn := m.conn(guildID)
	if conn == nil {
		_ = os.RemoveAll(workDir)
		return nil, errors.New("voice connection unavailable after join")
	}
	// Receiving is opt-in on disgo's connection, and the receiver is what makes
	// the UDP layer forward decrypted frames to us.
	conn.SetOpusFrameReceiver(&capture{mod: m, sess: sess, log: m.log})

	m.mu.Lock()
	m.sessions[guildID] = sess
	delete(m.emptySince, guildID)
	m.mu.Unlock()

	m.log.Info("recorder: started %s in guild %s channel %s by %s", id, guildID, channelID, startedBy)
	return sess, nil
}

// conn returns the live voice connection for a guild, if any.
func (m *RecorderModule) conn(guildID string) voice.Conn {
	if m.ctx == nil || m.ctx.VoiceManager == nil {
		return nil
	}
	c, ok := m.ctx.VoiceManager.Conn(guildID)
	if !ok {
		return nil
	}
	return c
}

// Stop finalizes the recording: closes spools, writes the zip, DMs the starter
// and leaves the channel.
func (m *RecorderModule) Stop(ctx context.Context, guildID, reason string) (manifest, error) {
	m.mu.Lock()
	sess, ok := m.sessions[guildID]
	if ok {
		delete(m.sessions, guildID)
	}
	delete(m.emptySince, guildID)
	m.mu.Unlock()

	if !ok {
		return manifest{}, errors.New("not recording in this server")
	}

	// Detach the receiver before closing spools so no late packet writes into a
	// closed file.
	if conn := m.conn(guildID); conn != nil {
		conn.SetOpusFrameReceiver(nil)
	}

	speakerTracks := sess.closeAllSpools()
	sess.mu.Lock()
	sess.reason = reason
	notes := append([]string(nil), sess.notes...)
	sess.mu.Unlock()

	endedAt := time.Now().UTC()
	mf := manifest{
		ID:        sess.id,
		GuildID:   sess.guildID,
		ChannelID: sess.channelID,
		Title:     sess.title,
		StartedAt: sess.startedAt,
		EndedAt:   endedAt,
		StartedBy: sess.startedBy,
		Speakers:  speakerTracks,
		Reason:    reason,
		Notes:     notes,
	}

	// Leave even when the artifact write fails: a stuck connection is worse than
	// a missing file, and the spools are still on disk for recovery.
	defer func() {
		if conn := m.conn(guildID); conn != nil {
			if err := m.ctx.VoiceManager.LeaveVoice(guildID); err != nil {
				m.log.Error("recorder: leave after stop failed: %v", err)
			}
		}
	}()

	if len(speakerTracks) == 0 {
		_ = os.RemoveAll(sess.workDir)
		return mf, errors.New("nothing was recorded: no audio was received")
	}

	// A manifest lives beside the working dir too, so a crash mid-zip leaves
	// something readable for a manual recovery.
	if _, err := m.store.writeZip(sess.id, filepath.Join(sess.workDir, "tracks"), preferManifest(mf)); err != nil {
		return mf, fmt.Errorf("write zip: %w", err)
	}
	_ = os.RemoveAll(sess.workDir)

	m.log.Info("recorder: finished %s (%d speaker(s), reason=%s)", mf.ID, len(mf.Speakers), reason)

	// Delivery is best-effort: the artifact exists on the server either way.
	go m.deliver(ctx, mf)
	return mf, nil
}

// preferManifest is a tiny hook kept for testability of the zip path.
func preferManifest(mf manifest) manifest { return mf }

// deliver DMs the zip to whoever started the recording.
func (m *RecorderModule) deliver(ctx context.Context, mf manifest) {
	if m.ctx == nil || m.ctx.Rest == nil {
		return
	}
	path, err := m.store.idPath(mf.ID)
	if err != nil {
		m.log.Error("recorder: %v", err)
		return
	}
	uid, err := parseSnowflake(mf.StartedBy)
	if err != nil {
		m.log.Error("recorder: bad starter id %q: %v", mf.StartedBy, err)
		return
	}

	dm, err := m.ctx.Rest.CreateDMChannel(uid)
	if err != nil {
		m.log.Error("recorder: cannot open DM with %s: %v", mf.StartedBy, err)
		return
	}

	f, err := os.Open(path)
	if err != nil {
		m.log.Error("recorder: cannot open artifact: %v", err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		m.log.Error("recorder: stat artifact: %v", err)
		return
	}

	summary := fmt.Sprintf(
		"**%s**\n%d speaker(s), %s, artifact %.1f MiB",
		mf.Title, len(mf.Speakers),
		mf.EndedAt.Sub(mf.StartedAt).Round(time.Second), float64(info.Size())/(1<<20),
	)

	const discordUploadLimit = 10 << 20 // 10 MiB, the non-boosted DM ceiling
	if info.Size() > discordUploadLimit {
		_, err = m.ctx.Rest.CreateMessage(dm.ID(), discord.MessageCreate{
			Content: summary + fmt.Sprintf(
				"\n\nThe file is %.1f MiB, over Discord's 10 MiB upload limit, so it was not attached. "+
					"Download it from the dashboard: %s",
				float64(info.Size())/(1<<20), mf.ID,
			),
		})
		if err != nil {
			m.log.Error("recorder: DM fallback failed: %v", err)
		}
		return
	}

	_, err = m.ctx.Rest.CreateMessage(dm.ID(), discord.MessageCreate{
		Content: summary,
		Files:   []*discord.File{{Name: mf.ID + ".zip", Reader: f}},
	})
	if err != nil {
		// Size is the usual reason an upload is refused even under the nominal
		// cap; report it rather than failing silently.
		m.log.Error("recorder: DM with attachment failed (%v); sending link only", err)
		if _, ferr := m.ctx.Rest.CreateMessage(dm.ID(), discord.MessageCreate{
			Content: summary + "\n\nThe attachment could not be uploaded. Download it from the dashboard: " + mf.ID,
		}); ferr != nil {
			m.log.Error("recorder: DM link fallback failed: %v", ferr)
		}
	}
}

// onVoiceStateUpdate is the auto-stop trigger: once nobody but bots is left in
// the recorded channel for longer than the grace period, finalize and leave.
func (m *RecorderModule) onVoiceStateUpdate(event *events.GuildVoiceStateUpdate) {
	if event == nil || m.ctx == nil {
		return
	}
	guildID := event.VoiceState.GuildID.String()

	m.mu.Lock()
	sess, ok := m.sessions[guildID]
	if !ok {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	if sess.channelID != voiceStateChannelID(event) {
		return
	}

	remaining := m.humansInChannel(guildID, sess.channelID)
	if remaining > 0 {
		m.mu.Lock()
		delete(m.emptySince, guildID)
		m.mu.Unlock()
		return
	}

	grace := m.autostopGrace(guildID)
	m.mu.Lock()
	since, seen := m.emptySince[guildID]
	if !seen {
		m.emptySince[guildID] = time.Now()
		m.mu.Unlock()
		m.log.Info("recorder: channel empty, will stop in %s unless someone rejoins", grace)
		return
	}
	m.mu.Unlock()

	if time.Since(since) < grace {
		return
	}

	m.log.Info("recorder: channel empty for %s, stopping", time.Since(since).Round(time.Second))
	if _, err := m.Stop(context.Background(), guildID, "empty_channel"); err != nil {
		m.log.Error("recorder: auto-stop failed: %v", err)
	}
}

// humansInChannel counts real people in the channel, excluding bots.
//
// Voice states carry no bot flag, so bot-ness is resolved through the member
// cache. A user we cannot classify counts as a human: ending a meeting because
// the cache was cold is worse than recording an empty room for a while longer.
func (m *RecorderModule) humansInChannel(guildID, channelID string) int {
	if m.ctx == nil || m.ctx.VoiceStates == nil {
		// Without a snapshot we cannot prove the channel is empty.
		return -1
	}
	selfID := ""
	if m.ctx.Bot != nil {
		selfID = m.ctx.Bot.GetSelfUserID()
	}
	n := 0
	for _, vs := range m.ctx.VoiceStates(guildID) {
		if vs.ChannelID == nil || vs.ChannelID.String() != channelID {
			continue
		}
		uid := vs.UserID.String()
		if uid == selfID {
			continue
		}
		if m.ctx.Bot != nil {
			if member := m.ctx.Bot.GetCachedMember(guildID, uid); member != nil {
				if member.User.Bot {
					continue
				}
			}
		}
		n++
	}
	return n
}

// voiceStateChannelID returns the channel the event's user moved into, or "".
func voiceStateChannelID(event *events.GuildVoiceStateUpdate) string {
	if event == nil || event.VoiceState.ChannelID == nil {
		return ""
	}
	return event.VoiceState.ChannelID.String()
}

func parseSnowflake(s string) (snowflake.ID, error) {
	return snowflake.Parse(s)
}

var _ commands.Interface = nil
