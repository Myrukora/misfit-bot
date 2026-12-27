package recorder

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/embed"
)

func recorderCommandContext(embeds *[]discord.Embed, text *string) *commands.Context {
	return &commands.Context{
		GuildID: ownerGuild,
		Author:  discord.User{ID: snowflake.ID(42)},
		Respond: func(in ...discord.Embed) error {
			*embeds = in
			return nil
		},
		ReplyText: func(s string) error {
			*text = s
			return nil
		},
	}
}

func TestRecorderUsageIsAWarningEmbed(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	var embeds []discord.Embed
	var text string
	ctx := recorderCommandContext(&embeds, &text)

	if err := m.execute(ctx); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if text != "" {
		t.Fatalf("plain-text reply = %q, want an embed", text)
	}
	if len(embeds) != 1 {
		t.Fatalf("embeds = %d, want 1", len(embeds))
	}
	e := embeds[0]
	if e.Color != embed.ColorWarning || e.Title != "⚠️ Usage" {
		t.Errorf("embed = color %#x, title %q; want warning usage", e.Color, e.Title)
	}
	if !strings.Contains(e.Description, "`/recorder start`") || !strings.Contains(e.Description, "`/recorder stop`") {
		t.Errorf("description = %q, want start and stop usage", e.Description)
	}
	if strings.Contains(e.Description, "join") || strings.Contains(e.Description, "leave") {
		t.Errorf("description = %q, contains removed voice subcommands", e.Description)
	}
}

func TestRecorderStartWithoutChannelIsAWarningEmbed(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	var embeds []discord.Embed
	var text string
	ctx := recorderCommandContext(&embeds, &text)

	if err := m.cmdStart(ctx, ownerGuild, "42"); err != nil {
		t.Fatalf("cmdStart: %v", err)
	}
	if text != "" || len(embeds) != 1 {
		t.Fatalf("reply text = %q, embeds = %d; want one embed", text, len(embeds))
	}
	e := embeds[0]
	if e.Color != embed.ColorWarning || e.Title != "⚠️ Usage" {
		t.Errorf("embed = color %#x, title %q; want warning usage", e.Color, e.Title)
	}
	if !strings.Contains(e.Description, "`/recorder start`") {
		t.Errorf("description = %q, want the start command", e.Description)
	}
}

func TestRecorderStopWithoutSessionIsAnErrorEmbed(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	var embeds []discord.Embed
	var text string
	ctx := recorderCommandContext(&embeds, &text)

	if err := m.cmdStop(ctx, ownerGuild, "42"); err != nil {
		t.Fatalf("cmdStop: %v", err)
	}
	if text != "" || len(embeds) != 1 {
		t.Fatalf("reply text = %q, embeds = %d; want one embed", text, len(embeds))
	}
	e := embeds[0]
	if e.Color != embed.ColorError || e.Title != "❌ Error" {
		t.Errorf("embed = color %#x, title %q; want error", e.Color, e.Title)
	}
	if !strings.Contains(e.Description, "Could not stop recording") {
		t.Errorf("description = %q, want a stop-specific error", e.Description)
	}
}

func TestRecorderStopWithoutAudioIsAWarningEmbed(t *testing.T) {
	m := newTestModule(t, 30*24*time.Hour)
	now := time.Now().UTC()
	m.sessions[ownerGuild] = &session{
		id:        "20261227T180411Z",
		guildID:   ownerGuild,
		startedBy: "42",
		startedAt: now,
		workDir:   filepath.Join(m.store.dir, "empty"),
		tracks:    make(map[string]*speakerTrack),
		t0:        now,
	}
	var embeds []discord.Embed
	var text string
	ctx := recorderCommandContext(&embeds, &text)

	if err := m.cmdStop(ctx, ownerGuild, "42"); err != nil {
		t.Fatalf("cmdStop: %v", err)
	}
	if text != "" || len(embeds) != 1 {
		t.Fatalf("reply text = %q, embeds = %d; want one embed", text, len(embeds))
	}
	e := embeds[0]
	if e.Color != embed.ColorWarning || e.Title != "🎙️ Recording" {
		t.Errorf("embed = color %#x, title %q; want recording warning", e.Color, e.Title)
	}
	if e.Description != "Stopped, but no audio was received." {
		t.Errorf("description = %q, want the concise no-audio message", e.Description)
	}
}
