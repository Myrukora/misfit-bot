package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	corecfg "github.com/misfit/bot/config"
	"github.com/misfit/bot/modules"
)

// ModuleName is the catalog name used by enabled_modules, /modules and the
// dashboard guild subtree.
const ModuleName = "recorder"

// errNothingRecorded distinguishes "no audio arrived" from "the artifact could
// not be written". The command layer reports them differently.
var errNothingRecorded = errors.New("nothing was recorded: no audio was received")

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
	// brief reconnect does not end a meeting. emptyTimers holds the follow-up
	// check that fires when the grace period expires: without it, a channel
	// that empties and then goes quiet would never stop the recording, because
	// no further voice event arrives to re-run the check.
	emptySince  map[string]time.Time
	emptyTimers map[string]*time.Timer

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
	m.emptyTimers = make(map[string]*time.Timer)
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
	for gid, sess := range m.sessions {
		if sess != nil {
			ids = append(ids, gid)
		}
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
	sess, recording := m.sessions[guildID]
	m.mu.Unlock()
	if recording && sess != nil {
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
	if err := validateGuildID(guildID); err != nil {
		return nil, err
	}

	// Reserve the guild BEFORE joining voice. Reserving afterwards left a
	// window where two /recorder start calls both passed the duplicate check
	// and joined the same channel, and the second SetOpusFrameReceiver stole
	// the first session's frames.
	m.mu.Lock()
	if existing, ok := m.sessions[guildID]; ok {
		m.mu.Unlock()
		if existing == nil {
			// Another Start is mid-join; it owns the reservation.
			return nil, errors.New("a recording is starting; try again in a moment")
		}
		return existing, fmt.Errorf("already recording (started by %s)", existing.startedBy)
	}
	m.sessions[guildID] = nil // reserved; a nil entry means "start in progress"
	delete(m.emptySince, guildID)
	if t := m.emptyTimers[guildID]; t != nil {
		t.Stop()
		delete(m.emptyTimers, guildID)
	}
	m.mu.Unlock()

	// release drops the reservation on any failure path below.
	release := func() {
		m.mu.Lock()
		if s, ok := m.sessions[guildID]; ok && s == nil {
			delete(m.sessions, guildID)
		}
		m.mu.Unlock()
	}

	now := time.Now().UTC()
	id := m.store.newID(now)
	workDir := filepath.Join(m.ctx.DataDir, "recordings", id)
	if err := os.MkdirAll(filepath.Join(workDir, "tracks"), 0o755); err != nil {
		release()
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
		release()
		return nil, fmt.Errorf("join voice: %w", err)
	}

	conn := m.conn(guildID)
	if conn == nil {
		_ = os.RemoveAll(workDir)
		release()
		return nil, errors.New("voice connection unavailable after join")
	}
	// Receiving is opt-in on disgo's connection, and the receiver is what makes
	// the UDP layer forward decrypted frames to us.
	conn.SetOpusFrameReceiver(&capture{mod: m, sess: sess, log: m.log})

	m.mu.Lock()
	m.sessions[guildID] = sess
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
//
// The guild stays reserved for the whole call. Dropping the session first (as an
// earlier version did) let a new Start attach to the same voice connection while
// this one was still archiving; the deferred LeaveVoice then disconnected the
// new recording.
func (m *RecorderModule) Stop(ctx context.Context, guildID, reason string) (manifest, error) {
	m.mu.Lock()
	sess, ok := m.sessions[guildID]
	if ok && sess == nil {
		// A Start is mid-join and owns the reservation; it will fail out.
		m.mu.Unlock()
		return manifest{}, errors.New("a recording is starting; try again in a moment")
	}
	if t := m.emptyTimers[guildID]; t != nil {
		t.Stop()
		delete(m.emptyTimers, guildID)
	}
	delete(m.emptySince, guildID)
	m.mu.Unlock()

	if !ok {
		return manifest{}, errors.New("not recording in this server")
	}

	// Everything below must run with the reservation still in place.
	defer func() {
		m.mu.Lock()
		if cur, still := m.sessions[guildID]; still && cur == sess {
			delete(m.sessions, guildID)
		}
		m.mu.Unlock()
	}()

	// Detach the receiver before closing spools so no late packet writes into a
	// closed file. disgo has no "unset"; passing nil still builds a receiver
	// whose Close() dereferences the nil callback and panics, so install an
	// inert receiver instead.
	if conn := m.conn(guildID); conn != nil {
		conn.SetOpusFrameReceiver(discardFrames{})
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
		if m.ctx != nil && m.ctx.VoiceManager != nil {
			if err := m.ctx.VoiceManager.LeaveVoice(guildID); err != nil {
				m.log.Error("recorder: leave after stop failed: %v", err)
			}
		}
	}()

	if len(speakerTracks) == 0 {
		_ = os.RemoveAll(sess.workDir)
		return mf, errNothingRecorded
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

// discardFrames is an inert OpusFrameReceiver. It is installed on stop in place
// of nil because disgo's defaultAudioReceiver.Close dereferences its receiver
// unconditionally: SetOpusFrameReceiver(nil) builds a receiver that panics the
// moment it is closed or a user is cleaned up.
type discardFrames struct{}

func (discardFrames) ReceiveOpusFrame(snowflake.ID, *voice.Packet) error { return nil }
func (discardFrames) CleanupUser(snowflake.ID)                           {}
func (discardFrames) Close()                                             {}

// preferManifest is a tiny hook kept for testability of the zip path.
func preferManifest(mf manifest) manifest { return mf }

// dashboardURL builds a link to this recording's page, or "" when the operator
// has not configured a public URL. The recorder has no other way to learn the
// dashboard's address, so the fallback message must degrade to spoken
// instructions rather than a bare id the user cannot click.
func (m *RecorderModule) dashboardURL(guildID, id string) string {
	if m.ctx == nil || m.ctx.CoreConfig == nil {
		return ""
	}
	cfg, ok := m.ctx.CoreConfig.(*corecfg.Config)
	if !ok || cfg == nil {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.Snapshot().Dashboard.PublicURL), "/")
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/g/%s/recorder", base, guildID)
}

// deliveryFallback is the "no attachment" message. It points at the dashboard
// when a public URL is configured and otherwise tells the user where to look.
func (m *RecorderModule) deliveryFallback(mf manifest, reason string) string {
	where := m.dashboardURL(mf.GuildID, mf.ID)
	if where == "" {
		where = "the dashboard's Recordings tab for this server"
	}
	return fmt.Sprintf("%s\n\n%s\nRecording id: `%s`\nDashboard: %s", mf.Title, reason, mf.ID, where)
}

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
			Content: summary + "\n\n" + m.deliveryFallback(mf, fmt.Sprintf(
				"The file is %.1f MiB, over Discord's 10 MiB upload limit, so it was not attached.",
				float64(info.Size())/(1<<20),
			)),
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
			Content: m.deliveryFallback(mf, "The attachment could not be uploaded."),
		}); ferr != nil {
			m.log.Error("recorder: DM link fallback failed: %v", ferr)
		}
	}
}

// onVoiceStateUpdate is the auto-stop trigger.
//
// Two things matter here and both were wrong before:
//
//   - A departure carries no destination channel, and a move carries the
//     destination, so comparing the session channel to the event's channel
//     skipped exactly the events that empty a room. The check is now "did this
//     event touch our channel", using OldVoiceState as well as the new state.
//   - Nothing re-ran the check when the grace period expired. Setting
//     emptySince and relying on a later event meant a room that emptied and
//     stayed quiet never stopped recording. A timer now fires the stop.
func (m *RecorderModule) onVoiceStateUpdate(event *events.GuildVoiceStateUpdate) {
	if event == nil || m.ctx == nil {
		return
	}
	guildID := event.VoiceState.GuildID.String()

	m.mu.Lock()
	sess, ok := m.sessions[guildID]
	m.mu.Unlock()
	if !ok || sess == nil {
		return
	}

	// Only events that involve the recorded channel can change its occupancy.
	if !touchesChannel(sess.channelID, event) {
		return
	}

	m.recheckEmptiness(guildID, sess.channelID)
}

// touchesChannel reports whether the voice state change involves channelID,
// either as the channel the user was in or the one they ended up in. A leave
// has no new channel; a move has a new one; both must count.
func touchesChannel(channelID string, event *events.GuildVoiceStateUpdate) bool {
	if channelID == "" {
		return false
	}
	if event.VoiceState.ChannelID != nil && event.VoiceState.ChannelID.String() == channelID {
		return true
	}
	if event.OldVoiceState.ChannelID != nil && event.OldVoiceState.ChannelID.String() == channelID {
		return true
	}
	return false
}

// recheckEmptiness measures the channel now and either clears the pending stop
// or arms a timer for when the grace period elapses.
//
// It is called both from voice events and from the timer itself, so an early
// wake-up (someone rejoined) is handled by the same code path.
func (m *RecorderModule) recheckEmptiness(guildID, channelID string) {
	remaining := m.humansInChannel(guildID, channelID)
	if remaining != 0 {
		// >0: someone is still there. -1: no snapshot, so we cannot prove
		// emptiness and must not stop. Either way, cancel the pending stop.
		m.clearEmpty(guildID)
		return
	}

	grace := m.autostopGrace(guildID)

	m.mu.Lock()
	since, seen := m.emptySince[guildID]
	if !seen {
		// Start the clock, then hand the follow-up to a timer: no further
		// event is guaranteed to arrive.
		m.emptySince[guildID] = time.Now()
		if t := m.emptyTimers[guildID]; t != nil {
			t.Stop()
		}
		m.emptyTimers[guildID] = time.AfterFunc(grace, func() {
			m.onEmptyTimer(guildID, channelID, grace)
		})
		m.mu.Unlock()
		m.log.Info("recorder: channel empty, will stop in %s unless someone rejoins", grace)
		return
	}
	elapsed := time.Since(since)
	m.mu.Unlock()

	if elapsed < grace {
		return
	}
	m.stopForEmptyChannel(guildID, elapsed)
}

// onEmptyTimer fires when the grace period expires. It re-measures rather than
// trusting the timer, because someone may have rejoined in the meantime.
func (m *RecorderModule) onEmptyTimer(guildID, channelID string, grace time.Duration) {
	if m.sessions == nil {
		return
	}
	m.mu.Lock()
	_, ok := m.sessions[guildID]
	m.mu.Unlock()
	if !ok {
		return
	}
	// A zero grace means "stop as soon as the channel is empty"; there is no
	// window in which a rejoin could still cancel it.
	if grace > 0 {
		m.recheckEmptiness(guildID, channelID)
		return
	}
	m.stopForEmptyChannel(guildID, 0)
}

// clearEmpty cancels any pending auto-stop for a guild.
func (m *RecorderModule) clearEmpty(guildID string) {
	m.mu.Lock()
	delete(m.emptySince, guildID)
	if t := m.emptyTimers[guildID]; t != nil {
		t.Stop()
		delete(m.emptyTimers, guildID)
	}
	m.mu.Unlock()
}

// stopForEmptyChannel finalizes a recording whose room has stayed empty.
func (m *RecorderModule) stopForEmptyChannel(guildID string, waited time.Duration) {
	m.log.Info("recorder: channel empty for %s, stopping", waited.Round(time.Second))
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

func parseSnowflake(s string) (snowflake.ID, error) {
	return snowflake.Parse(s)
}

var _ commands.Interface = nil
