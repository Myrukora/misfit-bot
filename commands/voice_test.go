package commands

import (
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// fakeVoice records what /voice asked the bot to do.
type fakeVoice struct {
	joined    string
	left      bool
	channelOf string
}

func (f *fakeVoice) VoiceJoin(_, channelID string) error { f.joined = channelID; return nil }
func (f *fakeVoice) VoiceLeave(string) error             { f.left = true; return nil }
func (f *fakeVoice) VoiceConnected(string) bool          { return f.joined != "" }
func (f *fakeVoice) VoiceChannelOf(_, _ string) string   { return f.channelOf }

// voiceBot is the minimum Interface surface /voice touches.
type voiceBot struct {
	Interface
	voice fakeVoice
}

func (b *voiceBot) VoiceJoin(g, c string) error                  { return b.voice.VoiceJoin(g, c) }
func (b *voiceBot) VoiceLeave(g string) error                    { return b.voice.VoiceLeave(g) }
func (b *voiceBot) VoiceConnected(g string) bool                 { return b.voice.VoiceConnected(g) }
func (b *voiceBot) VoiceChannelOf(g, u string) string            { return b.voice.VoiceChannelOf(g, u) }
func (b *voiceBot) GetCachedChannel(string) discord.GuildChannel { return nil }

func voiceCommand(t *testing.T) SlashCommand {
	t.Helper()
	for _, c := range CoreSlashCommands {
		if c.Name == "voice" {
			return c
		}
	}
	t.Fatal("/voice is not registered")
	return SlashCommand{}
}

// runVoice invokes the command with args and returns the reply text.
func runVoice(t *testing.T, bot Interface, guildID string, args ...string) (string, error) {
	t.Helper()
	var reply string
	ctx := &Context{
		Bot:       bot,
		GuildID:   guildID,
		Author:    discord.User{ID: snowflake.ID(42)},
		Args:      args,
		ReplyText: func(s string) error { reply = s; return nil },
		Respond:   func(...discord.Embed) error { return nil },
	}
	err := voiceCommand(t).Execute(ctx)
	return reply, err
}

// Summoning must NOT be privileged: recording is the gated action, not moving
// the bot. This is the whole point of splitting /voice out of /recorder.
func TestVoiceCommandIsUngated(t *testing.T) {
	cmd := voiceCommand(t)
	if cmd.OwnerOnly || cmd.SuperOwnerOnly {
		t.Fatal("/voice must be usable by anyone who can move a music bot")
	}
	if cmd.RequiredPerm != 0 {
		t.Errorf("/voice requires permissions %v; summoning should be open", cmd.RequiredPerm)
	}
}

// "/voice join" with no channel brings the bot to the caller.
func TestVoiceJoinDefaultsToCallersChannel(t *testing.T) {
	bot := &voiceBot{}
	bot.voice.channelOf = "111111111111111111"

	reply, err := runVoice(t, bot, "123456789012345678", "join")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if bot.voice.joined != "111111111111111111" {
		t.Fatalf("joined %q, want the caller's channel", bot.voice.joined)
	}
	if !strings.Contains(reply, "Joined") {
		t.Errorf("reply = %q, want a confirmation", reply)
	}
}

// An explicit channel wins over the caller's own.
func TestVoiceJoinUsesExplicitChannel(t *testing.T) {
	bot := &voiceBot{}
	bot.voice.channelOf = "111111111111111111"

	if _, err := runVoice(t, bot, "123456789012345678", "join", "222222222222222222"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if bot.voice.joined != "222222222222222222" {
		t.Fatalf("joined %q, want the explicit channel", bot.voice.joined)
	}
}

// When the caller's channel cannot be resolved the reply must say what to do,
// not just refuse.
func TestVoiceJoinWithoutKnownChannelExplains(t *testing.T) {
	bot := &voiceBot{} // channelOf == ""

	reply, err := runVoice(t, bot, "123456789012345678", "join")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if bot.voice.joined != "" {
		t.Fatalf("joined %q despite not knowing a channel", bot.voice.joined)
	}
	if !strings.Contains(reply, "/voice join channel:") {
		t.Errorf("reply = %q, want it to name the explicit-channel form", reply)
	}
}

func TestVoiceLeave(t *testing.T) {
	bot := &voiceBot{}
	bot.voice.joined = "111111111111111111"

	if _, err := runVoice(t, bot, "123456789012345678", "leave"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !bot.voice.left {
		t.Fatal("/voice leave did not disconnect")
	}
}

// Outside a guild there is no voice channel to join.
func TestVoiceRequiresGuild(t *testing.T) {
	bot := &voiceBot{}
	reply, err := runVoice(t, bot, "", "join")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if bot.voice.joined != "" {
		t.Fatal("joined voice with no guild context")
	}
	if !strings.Contains(reply, "server") {
		t.Errorf("reply = %q, want it to explain the guild requirement", reply)
	}
}

// A bot implementation without the voice capability must degrade clearly rather
// than panic (MCP virtual contexts, test doubles).
func TestVoiceWithoutCapabilityDegrades(t *testing.T) {
	bot := &noVoiceBot{}
	reply, err := runVoice(t, bot, "123456789012345678", "join")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(reply, "unavailable") {
		t.Errorf("reply = %q, want a clear 'unavailable' message", reply)
	}
}

type noVoiceBot struct{ Interface }

// VoiceOf must report the capability correctly.
func TestVoiceOfDetectsCapability(t *testing.T) {
	if _, ok := VoiceOf(&noVoiceBot{}); ok {
		t.Error("VoiceOf claimed a capability on a bot that has none")
	}
	if _, ok := VoiceOf(&voiceBot{}); !ok {
		t.Error("VoiceOf missed the capability on a bot that has it")
	}
}
