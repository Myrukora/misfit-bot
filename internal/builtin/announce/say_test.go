package announce

import (
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"

	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/embed"
	"github.com/misfit/bot/modules"
)

// fakeBot overrides only the cache lookups /say uses; the embedded
// commands.Interface keeps the rest of the surface nil (the leveling tests'
// trick).
type fakeBot struct {
	commands.Interface
	channels map[string]discord.GuildChannel
}

func (b *fakeBot) GetCachedChannel(id string) discord.GuildChannel { return b.channels[id] }

// fakeChannel overrides only Type().
type fakeChannel struct {
	discord.GuildChannel
	typ discord.ChannelType
}

func (c *fakeChannel) Type() discord.ChannelType { return c.typ }

func newSayHarness() (*AnnounceModule, *fakeBot) {
	b := &fakeBot{channels: map[string]discord.GuildChannel{
		"5": &fakeChannel{typ: discord.ChannelTypeGuildText},
		"6": &fakeChannel{typ: discord.ChannelTypeGuildVoice},
	}}
	m := &AnnounceModule{ok: true}
	m.ctx = &modules.Context{Bot: b}
	return m, b
}

func TestSayValidate(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"empty", "", "Nothing to say."},
		{"whitespace only", "   \n ", "Nothing to say."},
		{"normal markdown", "hello **world**", ""},
		{"exactly at cap", strings.Repeat("a", 2000), ""},
		{"one over cap", strings.Repeat("a", 2001), "That message is too long for /say. Keep it under 2000 characters."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sayValidate(tc.text); got != tc.want {
				t.Errorf("sayValidate(%d chars) = %q, want %q", len(tc.text), got, tc.want)
			}
		})
	}
}

func TestSayAllowedMentions(t *testing.T) {
	am := sayAllowedMentions()
	if am == nil || len(am.Parse) != 2 {
		t.Fatalf("AllowedMentions = %+v, want a roles+users parse policy", am)
	}
	have := map[discord.AllowedMentionType]bool{}
	for _, p := range am.Parse {
		have[p] = true
	}
	if !have[discord.AllowedMentionTypeRoles] || !have[discord.AllowedMentionTypeUsers] {
		t.Errorf("parse = %v, want roles+users", am.Parse)
	}
	if have[discord.AllowedMentionTypeEveryone] {
		t.Error("@everyone must never parse in /say")
	}
}

func TestSayChannelTypeOK(t *testing.T) {
	for _, typ := range sayChannelTypes {
		if !sayChannelTypeOK(typ) {
			t.Errorf("sayChannelTypeOK(%d) = false, want true", typ)
		}
	}
	for _, typ := range []discord.ChannelType{
		discord.ChannelTypeGuildVoice, discord.ChannelTypeGuildCategory,
		discord.ChannelTypeGuildStageVoice, discord.ChannelTypeGuildForum,
		discord.ChannelTypeGuildMedia,
	} {
		if sayChannelTypeOK(typ) {
			t.Errorf("sayChannelTypeOK(%d) = true, want false", typ)
		}
	}
}

// TestSayCommand pins the response paths: a same-channel say rides the
// interaction response (one message, no confirmation embed), bad input yields
// a red error embed and sends nothing, and a cross-channel post without a REST
// client fails cleanly.
func TestSayCommand(t *testing.T) {
	m, b := newSayHarness()

	var sent discord.MessageCreate
	var gotEmbeds []discord.Embed
	ctx := &commands.Context{
		Bot:       b,
		ChannelID: "5",
		GuildID:   "1",
		Author:    discord.User{ID: 9},
		Respond: func(e ...discord.Embed) error {
			gotEmbeds = append(gotEmbeds, e...)
			return nil
		},
		RespondMessage: func(mc discord.MessageCreate) (*discord.Message, error) {
			sent = mc
			return &discord.Message{}, nil
		},
	}

	// Valid same-channel say: RespondMessage carries content + mention policy.
	ctx.Args = []string{"hello **world**"}
	if err := m.sayCommand(ctx); err != nil {
		t.Fatalf("sayCommand: %v", err)
	}
	if sent.Content != "hello **world**" {
		t.Errorf("content = %q, want the verbatim text", sent.Content)
	}
	if sent.AllowedMentions == nil {
		t.Fatal("message carries no AllowedMentions policy")
	}
	for _, p := range sent.AllowedMentions.Parse {
		if p == discord.AllowedMentionTypeEveryone {
			t.Error("@everyone leaked into the /say mention policy")
		}
	}
	if len(gotEmbeds) != 0 {
		t.Errorf("same-channel say added %d confirmation embeds, want 0", len(gotEmbeds))
	}

	// Empty text: red error embed, nothing sent.
	sent = discord.MessageCreate{}
	gotEmbeds = nil
	ctx.Args = []string{"  "}
	if err := m.sayCommand(ctx); err != nil {
		t.Fatalf("sayCommand(empty): %v", err)
	}
	if len(gotEmbeds) != 1 || gotEmbeds[0].Color != embed.ColorError {
		t.Errorf("embeds = %+v, want one ColorError embed", gotEmbeds)
	}
	if sent.Content != "" {
		t.Error("message sent despite the validation error")
	}

	// Over-length: red error embed, nothing sent.
	gotEmbeds = nil
	ctx.Args = []string{strings.Repeat("a", 2001)}
	if err := m.sayCommand(ctx); err != nil {
		t.Fatalf("sayCommand(long): %v", err)
	}
	if len(gotEmbeds) != 1 || gotEmbeds[0].Color != embed.ColorError {
		t.Errorf("over-length embeds = %+v, want one ColorError embed", gotEmbeds)
	}

	// Target is a voice channel: red error embed, nothing sent.
	gotEmbeds = nil
	ctx.Args = []string{"hi", "6"}
	if err := m.sayCommand(ctx); err != nil {
		t.Fatalf("sayCommand(voice): %v", err)
	}
	if len(gotEmbeds) != 1 || gotEmbeds[0].Color != embed.ColorError {
		t.Errorf("voice-channel embeds = %+v, want one ColorError embed", gotEmbeds)
	}

	// Cross-channel without a REST client: clean error, no panic.
	gotEmbeds = nil
	m.ctx.Rest = nil
	ctx.Args = []string{"hi", "5"}
	ctx.ChannelID = "7"
	if err := m.sayCommand(ctx); err != nil {
		t.Fatalf("sayCommand(no rest): %v", err)
	}
	if len(gotEmbeds) != 1 || gotEmbeds[0].Color != embed.ColorError {
		t.Errorf("no-REST embeds = %+v, want one ColorError embed", gotEmbeds)
	}
}
