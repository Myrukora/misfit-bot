package recorder

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/embed"
	"github.com/misfit/bot/modules"
)

const (
	defaultRetentionDays     = 30
	defaultAutostopGraceSecs = 90

	cfgKeyRetention  = "retention_days"
	cfgKeyAutostopNS = "autostop_grace_seconds"
	cfgKeyEnabled    = "enabled"
)

// SlashCommands exposes the recorder tree.
//
// start/stop are privileged: recording a staff meeting is an elevated action.
// A slash command's OwnerOnly flag is per command, not per subcommand, so the
// tree is declared ungated and Execute re-checks the privileged subcommands
// against IsOwner/IsElevated — the same predicate the dispatcher applies to an
// OwnerOnly command (elevated does NOT bypass OwnerOnly there, and here it is
// explicit).
//
// Moving the bot between channels is NOT this module's job: that lives in the
// core /voice command, which is ungated because the voice connection is shared
// with music playback and summoning a bot is not a privileged act. The recorder
// only owns the actions that create an archive, and those stay gated.
func (m *RecorderModule) SlashCommands() []commands.SlashCommand {
	return []commands.SlashCommand{
		{
			Name:        "recorder",
			Description: "Record a voice channel as one audio track per speaker.",
			Category:    "recorder",
			Execute:     m.execute,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name:        "start",
					Description: "Start recording the voice channel you are in.",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "stop",
					Description: "Stop recording and receive the archive by DM.",
				},
			},
		},
	}
}

// privilegedSub reports whether a subcommand requires owner/elevated.
func privilegedSub(name string) bool {
	return name == "start" || name == "stop"
}

// execute dispatches the recorder subcommand.
func (m *RecorderModule) execute(ctx *commands.Context) error {
	if ctx == nil {
		return errors.New("recorder: nil context")
	}
	if len(ctx.Args) == 0 {
		return ctx.Respond(embed.Warning("⚠️ Usage", "`/recorder start` or `/recorder stop`."))
	}
	sub := strings.ToLower(ctx.Args[0])
	guildID := ctx.GuildID
	userID := ctx.Author.ID.String()

	if guildID == "" {
		return ctx.Respond(embed.Error("❌ Error", "The recorder only works in a server."))
	}
	if m.ctx == nil {
		return ctx.Respond(embed.Error("❌ Error", "Recorder is unavailable on this bot."))
	}

	if privilegedSub(sub) {
		if !m.isStaff(userID) {
			return ctx.Respond(embed.Error("❌ Error", "Only staff can start or stop recording."))
		}
	}
	// The enabled switch gates STARTING a recording, not cleaning one up.
	// Refusing stop/leave here stranded an in-progress recording (and the bot
	// in voice) the moment staff flipped the switch off.
	if sub == "start" && !m.enabled(guildID) {
		return ctx.Respond(embed.Error("❌ Error", "Recording is disabled on this server."))
	}

	switch sub {
	case "start":
		return m.cmdStart(ctx, guildID, userID)
	case "stop":
		return m.cmdStop(ctx, guildID, userID)
	}
	return ctx.Respond(embed.Warning("⚠️ Usage", "`/recorder start` or `/recorder stop`."))
}

// isStaff matches the dispatcher's gate for privileged actions: the configured
// owner or an elevated user.
func (m *RecorderModule) isStaff(userID string) bool {
	if m.ctx == nil || m.ctx.Bot == nil {
		return false
	}
	return m.ctx.Bot.IsOwner(userID) || m.ctx.Bot.IsElevated(userID)
}

// memberVoiceChannel returns the caller's current voice channel id, or "".
func (m *RecorderModule) memberVoiceChannel(guildID, userID string) string {
	if m.ctx == nil || m.ctx.VoiceStates == nil {
		return ""
	}
	for _, vs := range m.ctx.VoiceStates(guildID) {
		if vs.UserID.String() == userID && vs.ChannelID != nil {
			return vs.ChannelID.String()
		}
	}
	return ""
}

// channelName resolves a cached channel name, falling back to the id.
func (m *RecorderModule) channelName(channelID string) string {
	if m.ctx == nil || m.ctx.Bot == nil {
		return channelID
	}
	if ch := m.ctx.Bot.GetCachedChannel(channelID); ch != nil && ch.Name() != "" {
		return ch.Name()
	}
	return channelID
}

func (m *RecorderModule) cmdStart(ctx *commands.Context, guildID, userID string) error {
	channelID := m.memberVoiceChannel(guildID, userID)
	if channelID == "" {
		return ctx.Respond(embed.Warning("⚠️ Usage", "Join a voice channel first, then use `/recorder start`."))
	}
	name := m.channelName(channelID)

	if _, err := m.Start(context.Background(), guildID, channelID, userID, name); err != nil {
		return ctx.Respond(embed.Error("❌ Error", "Could not start recording: "+err.Error()))
	}
	return ctx.Respond(embed.Success("🎙️ Recording", fmt.Sprintf(
		"Recording **%s**.\nThe archive will be sent by DM.", name,
	)))
}

func (m *RecorderModule) cmdStop(ctx *commands.Context, guildID, userID string) error {
	mf, err := m.Stop(context.Background(), guildID, "command")
	if err != nil {
		// A non-empty manifest id means the session was found and finalized;
		// the failure was in producing the artifact, NOT in capturing audio.
		// Reporting "nothing was recorded" for a failed zip write sent the
		// operator looking for a capture problem that did not exist.
		if mf.ID != "" {
			if errors.Is(err, errNothingRecorded) {
				return ctx.Respond(embed.Warning("🎙️ Recording", "Stopped, but no audio was received."))
			}
			return ctx.Respond(embed.Error("❌ Error", fmt.Sprintf(
				"Stopped, but the archive could not be saved: %s (id %s).", err, mf.ID,
			)))
		}
		return ctx.Respond(embed.Error("❌ Error", "Could not stop recording: "+err.Error()))
	}
	size, _ := m.store.size(mf.ID)
	return ctx.Respond(embed.Success("🎙️ Recording saved", fmt.Sprintf(
		"Saved **%s**: %d speaker(s), %s, %.1f MiB.\nThe archive is on its way to <@%s> by DM.",
		mf.ID, len(mf.Speakers),
		mf.EndedAt.Sub(mf.StartedAt).Round(time.Second),
		float64(size)/(1<<20),
		mf.StartedBy,
	)))
}

// ── per-guild config ──────────────────────────────────────────────────────

// WebConfigSchema exposes the settings on the dashboard's generic panel.
func (m *RecorderModule) WebConfigSchema() []modules.ConfigField {
	// 0 is offered as "keep forever", matching store.expired's contract: a
	// non-positive window never deletes.
	retMin, retMax := 0.0, 365.0
	graceMin, graceMax := 0.0, 900.0
	return []modules.ConfigField{
		{
			Key:         cfgKeyEnabled,
			Label:       "Enable recorder",
			Help:        "Allow recordings in this server.",
			Type:        modules.FieldTypeToggle,
			Scope:       "guild",
			GuildScoped: true,
		},
		{
			Key:         cfgKeyRetention,
			Label:       "Retention (days)",
			Help:        "Recordings older than this are deleted automatically. Default 30. Set 0 to keep recordings forever.",
			Type:        modules.FieldTypeNumber,
			Min:         &retMin,
			Max:         &retMax,
			Scope:       "guild",
			GuildScoped: true,
		},
		{
			Key:         cfgKeyAutostopNS,
			Label:       "Auto-stop grace (seconds)",
			Help:        "How long the channel must stay empty before recording stops. Default 90.",
			Type:        modules.FieldTypeNumber,
			Min:         &graceMin,
			Max:         &graceMax,
			Scope:       "guild",
			GuildScoped: true,
		},
	}
}

func (m *RecorderModule) WebGetConfig(guildID string) (map[string]string, error) {
	return map[string]string{
		cfgKeyEnabled:    strconv.FormatBool(m.enabled(guildID)),
		cfgKeyRetention:  strconv.Itoa(m.retentionDays(guildID)),
		cfgKeyAutostopNS: strconv.Itoa(int(m.autostopGrace(guildID).Seconds())),
	}, nil
}

func (m *RecorderModule) WebSetConfig(guildID, key, value string) error {
	if guildID == "" {
		return errors.New("recorder settings are per-server")
	}
	switch key {
	case cfgKeyEnabled:
		b, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return errors.New("enabled must be true or false")
		}
		return m.setGuildSetting(guildID, cfgKeyEnabled, strconv.FormatBool(b))
	case cfgKeyRetention:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 || n > 365 {
			return errors.New("retention must be between 0 and 365 days (0 = keep forever)")
		}
		return m.setGuildSetting(guildID, cfgKeyRetention, strconv.Itoa(n))
	case cfgKeyAutostopNS:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 || n > 900 {
			return errors.New("grace must be between 0 and 900 seconds")
		}
		return m.setGuildSetting(guildID, cfgKeyAutostopNS, strconv.Itoa(n))
	}
	return fmt.Errorf("unknown setting %q", key)
}

// ── settings accessors (defaults when unset) ──────────────────────────────

func (m *RecorderModule) retentionDays(guildID string) int {
	if v, ok := m.guildSetting(guildID, cfgKeyRetention); ok {
		// 0 is meaningful: it means "keep forever". Only an unparseable or
		// negative value falls back to the default.
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return defaultRetentionDays
}

func (m *RecorderModule) autostopGrace(guildID string) time.Duration {
	if v, ok := m.guildSetting(guildID, cfgKeyAutostopNS); ok {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
	}
	return defaultAutostopGraceSecs * time.Second
}

func (m *RecorderModule) enabled(guildID string) bool {
	if v, ok := m.guildSetting(guildID, cfgKeyEnabled); ok {
		return v == "true"
	}
	return true
}

var _ = snowflake.ID(0)
