package recorder

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

// ── auto-stop ─────────────────────────────────────────────────────────────

const recChannel = "111111111111111111"

func voiceStateEvent(guildID, channelID string, oldChannelID string) *events.GuildVoiceStateUpdate {
	ev := &events.GuildVoiceStateUpdate{
		GenericGuildVoiceState: &events.GenericGuildVoiceState{
			VoiceState: discord.VoiceState{
				GuildID: snowflake.ID(1),
			},
		},
	}
	// GuildID must stringify to the real id string, so parse it in.
	gid, err := snowflake.Parse(guildID)
	if err == nil {
		ev.VoiceState.GuildID = gid
	}
	if channelID != "" {
		id, err := snowflake.Parse(channelID)
		if err == nil {
			ev.VoiceState.ChannelID = &id
		}
	}
	if oldChannelID != "" {
		id, err := snowflake.Parse(oldChannelID)
		if err == nil {
			ev.OldVoiceState.ChannelID = &id
		}
	}
	return ev
}

// 111111111111111111 is a valid snowflake (numeric, 18 digits).
func TestTouchesChannelCountsDepartures(t *testing.T) {
	// A departure: no new channel, old channel is ours. This is exactly the
	// case the old code skipped.
	leave := voiceStateEvent(ownerGuild, "", recChannel)
	if !touchesChannel(recChannel, leave) {
		t.Error("a departure from the recorded channel was not recognised")
	}

	// A move away: new channel differs, old channel is ours.
	moveAway := voiceStateEvent(ownerGuild, otherGuild, recChannel)
	if !touchesChannel(recChannel, moveAway) {
		t.Error("a move out of the recorded channel was not recognised")
	}

	// A move in: new channel is ours.
	moveIn := voiceStateEvent(ownerGuild, recChannel, otherGuild)
	if !touchesChannel(recChannel, moveIn) {
		t.Error("a move into the recorded channel was not recognised")
	}

	// Unrelated traffic must not arm anything.
	unrelated := voiceStateEvent(ownerGuild, otherGuild, otherGuild)
	if touchesChannel(recChannel, unrelated) {
		t.Error("an unrelated channel change touched the recorded channel")
	}
}

// emptiesChannel is the module-level helper the auto-stop path uses to decide
// whether the recorded room still has people in it.
func TestHumansInChannelExcludesBotAndSelf(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	self := "999999999999999999"
	m.ctx = &modules.Context{
		VoiceStates: func(string) []discord.VoiceState {
			selfID := snowflake.ID(999999999999999999)
			humanID := snowflake.ID(123123123123123123)
			chanID := snowflake.ID(111111111111111111)
			return []discord.VoiceState{
				{UserID: selfID, ChannelID: &chanID},
				{UserID: humanID, ChannelID: &chanID},
			}
		},
		Bot: &selfIDBot{self: self},
	}
	if got := m.humansInChannel(ownerGuild, recChannel); got != 1 {
		t.Fatalf("humansInChannel = %d, want 1 (self excluded)", got)
	}
}

// selfIDBot is the minimal commands.Interface surface humansInChannel touches.
// It embeds the interface so it satisfies the whole contract; only the methods
// the recorder actually calls are implemented.
type selfIDBot struct {
	commands.Interface
	self string
}

func (b *selfIDBot) GetSelfUserID() string { return b.self }
func (b *selfIDBot) GetCachedMember(string, string) *discord.Member {
	return nil
}

// ── retention ─────────────────────────────────────────────────────────────

// Zero retention must survive the round trip: stored 0 means "keep forever",
// not "fall back to 30 days".
func TestZeroRetentionIsHonoured(t *testing.T) {
	m := withTempDataDir(t)

	if err := m.setGuildSetting(ownerGuild, cfgKeyRetention, "0"); err != nil {
		t.Fatalf("setGuildSetting(0) = %v, want nil", err)
	}
	if got := m.retentionDays(ownerGuild); got != 0 {
		t.Fatalf("retentionDays = %d, want 0 (keep forever)", got)
	}
	// The resolver the sweeper uses must therefore report a non-positive
	// window, which store.expired reads as "never delete".
	if got := m.sweepRetention(ownerGuild); got > 0 {
		t.Fatalf("sweepRetention = %v, want a non-positive window", got)
	}
}

// The dashboard must accept 0 and reject negatives.
func TestWebSetConfigRetentionBounds(t *testing.T) {
	m := withTempDataDir(t)

	if err := m.WebSetConfig(ownerGuild, cfgKeyRetention, "0"); err != nil {
		t.Errorf("WebSetConfig(0) = %v, want nil", err)
	}
	if err := m.WebSetConfig(ownerGuild, cfgKeyRetention, "-1"); err == nil {
		t.Error("WebSetConfig(-1) = nil, want an error")
	}
	if err := m.WebSetConfig(ownerGuild, cfgKeyRetention, "366"); err == nil {
		t.Error("WebSetConfig(366) = nil, want an error")
	}
}

// A nil resolver must fall back to the DEFAULT window, not to keep-forever.
func TestNilResolverUsesDefaultWindow(t *testing.T) {
	dir := t.TempDir()
	retention := 30 * 24 * time.Hour
	s := newStore(dir, retention)
	now := time.Now().UTC()

	id := seedRecording(t, s, now.Add(-40*24*time.Hour), ownerGuild)
	if id == "" {
		t.Fatal("seed failed")
	}

	removed, err := s.sweep(now, nil)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(removed) != 1 {
		t.Fatalf("sweep with a nil resolver removed %v, want the 40-day-old archive", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".zip")); !os.IsNotExist(err) {
		t.Errorf("archive survived despite exceeding the default window (err=%v)", err)
	}
}

// ── settings corruption ───────────────────────────────────────────────────

// Corrupt settings must not be silently treated as "all defaults": the read
// reports the failure, and a save refuses rather than overwriting the file.
func TestCorruptSettingsAreNotSilentlyDefaults(t *testing.T) {
	m := withTempDataDir(t)
	path := filepath.Join(m.ctx.DataDir, "guilds", ownerGuild+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reading falls back to defaults (nothing else is possible) but must not
	// panic or claim the value was configured.
	if got := m.retentionDays(ownerGuild); got != defaultRetentionDays {
		t.Errorf("retentionDays = %d, want the default %d", got, defaultRetentionDays)
	}

	// Saving must refuse: writing now would replace every other stored setting
	// with a default.
	err := m.setGuildSetting(ownerGuild, cfgKeyAutostopNS, "30")
	if err == nil {
		t.Fatal("setGuildSetting overwrote an unreadable settings file")
	}
	if !strings.Contains(err.Error(), "unreadable settings") {
		t.Errorf("error = %v, want it to name the unreadable settings file", err)
	}

	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(raw) != "{not json" {
		t.Errorf("the corrupt file was rewritten: %q", raw)
	}
}

// ── helpers ───────────────────────────────────────────────────────────────

// withTempDataDir builds a module whose ctx points at a temp DataDir, for the
// tests that exercise the settings file.
func withTempDataDir(t *testing.T) *RecorderModule {
	t.Helper()
	m := newTestModule(t, 30*24*time.Hour)
	m.ctx = &modules.Context{DataDir: t.TempDir()}
	return m
}

// The end-to-end auto-stop: an empty channel must finalize the recording on a
// timer, without waiting for another voice event to arrive. The old code set
// emptySince and returned, so a room that emptied and stayed quiet recorded
// forever.
func TestEmptyChannelStopsOnTimer(t *testing.T) {
	m := withTempDataDir(t)
	self := "999999999999999999"
	m.ctx.VoiceStates = func(string) []discord.VoiceState {
		// Only the bot itself is present: the room is empty of humans.
		selfID := snowflake.ID(999999999999999999)
		chanID := snowflake.ID(111111111111111111)
		return []discord.VoiceState{{UserID: selfID, ChannelID: &chanID}}
	}
	m.ctx.Bot = &selfIDBot{self: self}
	m.log = nopLogger{}
	_ = m.setGuildSetting(ownerGuild, cfgKeyAutostopNS, "0")

	now := time.Now().UTC()
	id := m.store.newID(now)
	workDir := filepath.Join(m.ctx.DataDir, "recordings", id)
	if err := os.MkdirAll(filepath.Join(workDir, "tracks"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Give the session a real track so finalization writes an artifact rather
	// than bailing out with "nothing recorded".
	spool, err := newSpoolWriter(filepath.Join(workDir, "tracks", "1.opus"))
	if err != nil {
		t.Fatal(err)
	}
	if err := spool.write(testOpusFrame(20), 1, now); err != nil {
		t.Fatal(err)
	}

	sess := &session{
		id:        id,
		guildID:   ownerGuild,
		channelID: recChannel,
		title:     "test",
		startedBy: self,
		startedAt: now,
		workDir:   workDir,
		tracks:    map[string]*speakerTrack{"1": {UserID: 1, Tag: "one", File: "tracks/1.opus", Spool: spool}},
		t0:        now,
	}
	m.sessions[ownerGuild] = sess

	// One departure event is enough: the timer must carry it from here.
	m.recheckEmptiness(ownerGuild, recChannel)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		_, still := m.sessions[ownerGuild]
		m.mu.Unlock()
		if !still {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	m.mu.Lock()
	_, still := m.sessions[ownerGuild]
	m.mu.Unlock()
	if still {
		t.Fatal("the channel emptied but the recording never stopped (no timer fired)")
	}
	if _, err := os.Stat(filepath.Join(m.store.dir, id+".zip")); err != nil {
		t.Errorf("auto-stop did not produce an archive: %v", err)
	}
}

// nopLogger silences the module's logging in tests.
type nopLogger struct{}

func (nopLogger) Debug(string, ...any) {}
func (nopLogger) Info(string, ...any)  {}
func (nopLogger) Warn(string, ...any)  {}
func (nopLogger) Error(string, ...any) {}
