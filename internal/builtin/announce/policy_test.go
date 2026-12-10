package announce

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestEveryoneTokenIn(t *testing.T) {
	cases := map[string]bool{
		"hello @everyone":     true,
		"@here status":        true,
		"@everyone and @here": true,
		"plain message":       false,
		"@everybody":          false,
		"":                    false,
	}
	for in, want := range cases {
		if got := everyoneTokenIn(in); got != want {
			t.Errorf("everyoneTokenIn(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestEveryoneWarning(t *testing.T) {
	cases := []struct {
		hasPing, flagOn, canPing bool
		want                     string
	}{
		{false, true, true, ""},
		{false, false, false, ""},
		{true, false, true, "@everyone is off on this server. It will not ping."},
		{true, false, false, "@everyone is off on this server. It will not ping."},
		{true, true, false, "@everyone will not ping: you don't have the permission."},
		{true, true, true, "This will ping @everyone."},
	}
	for _, tc := range cases {
		if got := everyoneWarning(tc.hasPing, tc.flagOn, tc.canPing); got != tc.want {
			t.Errorf("everyoneWarning(%v, %v, %v) = %q, want %q", tc.hasPing, tc.flagOn, tc.canPing, got, tc.want)
		}
	}
}

func TestAllowedMentionsFor(t *testing.T) {
	cases := []struct {
		hasPing, flagOn, canPing bool
		wantEveryone             bool
	}{
		{false, false, false, false},
		{false, true, true, false},
		{true, false, false, false},
		{true, false, true, false},
		{true, true, false, false},
		{true, true, true, true},
	}
	for _, tc := range cases {
		am := allowedMentionsFor(tc.hasPing, tc.flagOn, tc.canPing)
		if !slices.Contains(am.Parse, discord.AllowedMentionTypeRoles) ||
			!slices.Contains(am.Parse, discord.AllowedMentionTypeUsers) {
			t.Errorf("roles and users must always parse (case %+v)", tc)
		}
		gotEveryone := slices.Contains(am.Parse, discord.AllowedMentionTypeEveryone)
		if gotEveryone != tc.wantEveryone {
			t.Errorf("allowedMentionsFor(%v, %v, %v): everyone parsed = %v, want %v",
				tc.hasPing, tc.flagOn, tc.canPing, gotEveryone, tc.wantEveryone)
		}
	}
}

func TestCopyEmbeds(t *testing.T) {
	ts := time.Now()
	src := []discord.Embed{{
		Title:       "t",
		Description: "d",
		URL:         "u",
		Color:       0x123456,
		Timestamp:   &ts,
		Footer:      &discord.EmbedFooter{Text: "f"},
		Image:       &discord.EmbedResource{URL: "i"},
		Author:      &discord.EmbedAuthor{Name: "a"},
		Fields:      []discord.EmbedField{{Name: "n", Value: "v"}},
	}}
	got := copyEmbeds(src)
	if len(got) != 1 {
		t.Fatalf("copied %d embeds, want 1", len(got))
	}
	g := got[0]
	if g.Title != "t" || g.Description != "d" || g.URL != "u" || g.Color != 0x123456 {
		t.Errorf("scalar fields not copied: %+v", g)
	}
	if g.Timestamp == nil || !g.Timestamp.Equal(ts) {
		t.Error("timestamp not copied")
	}
	if g.Footer == nil || g.Footer.Text != "f" || g.Image == nil || g.Image.URL != "i" || g.Author == nil || g.Author.Name != "a" {
		t.Errorf("pointer fields not copied: %+v", g)
	}
	if len(g.Fields) != 1 || g.Fields[0].Name != "n" || g.Fields[0].Value != "v" {
		t.Errorf("fields not copied: %+v", g.Fields)
	}
	// The fields slice must be independent of the source (no aliasing).
	g.Fields[0].Value = "changed"
	if src[0].Fields[0].Value != "v" {
		t.Error("copied Fields slice aliases the source")
	}
	if copyEmbeds(nil) != nil {
		t.Error("nil in, nil out")
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("abc", 5); got != "abc" {
		t.Errorf("short string modified: %q", got)
	}
	if got := truncateRunes("abcdef", 3); got != "abc..." {
		t.Errorf("truncate = %q, want %q", got, "abc...")
	}
	if got := truncateRunes("日本語テスト", 3); got != "日本語..." {
		t.Errorf("rune-unsafe truncation: %q", got)
	}
}

func TestMentionsValue(t *testing.T) {
	if got := mentionsValue(nil, false, false); got != "roles: none; @everyone: not present" {
		t.Errorf("empty mentions = %q", got)
	}
	got := mentionsValue([]snowflake.ID{snowflake.ID(10), snowflake.ID(11)}, true, true)
	if !strings.Contains(got, "<@&10>") || !strings.Contains(got, "<@&11>") || !strings.Contains(got, "@everyone: fired") {
		t.Errorf("fired mentions = %q", got)
	}
	got = mentionsValue([]snowflake.ID{snowflake.ID(10)}, true, false)
	if !strings.Contains(got, "@everyone: inert") {
		t.Errorf("inert mentions = %q", got)
	}
}

func TestGuildPermsToChannel(t *testing.T) {
	view := discord.PermissionViewChannel
	send := discord.PermissionSendMessages
	admin := discord.PermissionAdministrator

	// Administrator bypasses overwrites entirely.
	got := guildPermsToChannel(view|send|admin,
		[]overwriteEntry{{id: 100, deny: send | view, kind: owEveryone}}, nil, 1, 100)
	if got != ^discord.Permissions(0) {
		t.Errorf("admin should bypass overwrites, got %b", got)
	}
	// A held role's deny applies.
	got = guildPermsToChannel(view|send,
		[]overwriteEntry{{id: 10, deny: send, kind: owRole, pos: 5}}, []snowflake.ID{10}, 1, 100)
	if got != view {
		t.Errorf("role deny failed: %b", got)
	}
	// An unheld role's overwrite is ignored.
	got = guildPermsToChannel(view|send,
		[]overwriteEntry{{id: 11, deny: send, kind: owRole, pos: 1}}, []snowflake.ID{10}, 1, 100)
	if got != view|send {
		t.Errorf("unheld role overwrite applied: %b", got)
	}
	// The member overwrite applies last and beats an everyone allow.
	got = guildPermsToChannel(view,
		[]overwriteEntry{
			{id: 100, allow: send, kind: owEveryone},
			{id: 1, deny: send, kind: owMember},
		}, nil, 1, 100)
	if got != view {
		t.Errorf("member deny should beat the everyone allow: %b", got)
	}
	// No overwrites: the guild-level perms pass through unchanged.
	got = guildPermsToChannel(view|send, nil, nil, 1, 100)
	if got != view|send {
		t.Errorf("passthrough failed: %b", got)
	}
}
