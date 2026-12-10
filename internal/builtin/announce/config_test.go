package announce

import (
	"reflect"
	"testing"
	"time"

	corecfg "github.com/misfit/bot/config"
)

// TestAnnounceGuildFor pins the default-on resolution: an unconfigured guild
// and a guild with no enabled key are both ENABLED; only an explicit
// enabled: false disables. TTL falls back to 300s when unset or negative, and
// allowlists stay empty (callers treat empty as no restriction).
func TestAnnounceGuildFor(t *testing.T) {
	on := true
	off := false
	core := &corecfg.Config{}
	core.Announce = corecfg.AnnounceConfig{Guilds: map[string]corecfg.AnnounceGuild{
		"111": {},
		"222": {Enabled: &off, TTLSeconds: 60},
		"333": {Enabled: &on, AllowEveryone: true, AuditChannel: "444", SuppressEmbeds: true, TTLSeconds: 90,
			AllowUsers: []string{"555"}, AllowRoles: []string{"666"}},
	}}

	cases := []struct {
		name string
		gid  string
		want guildSettings
	}{
		{"unconfigured guild is default-on", "999", guildSettings{Enabled: true, TTL: defaultTTL}},
		{"absent enabled key is default-on", "111", guildSettings{Enabled: true, TTL: defaultTTL}},
		{"explicit false disables, ttl resolves", "222", guildSettings{Enabled: false, TTL: 60 * time.Second}},
		{"full settings resolve", "333", guildSettings{
			Enabled: true, AllowEveryone: true, AuditChannel: "444", SuppressEmbeds: true,
			TTL: 90 * time.Second, AllowUsers: []string{"555"}, AllowRoles: []string{"666"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := announceGuildFor(core, tc.gid); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("announceGuildFor(%q) = %+v, want %+v", tc.gid, got, tc.want)
			}
		})
	}

	// A nil core config (none wired) must not panic and keeps default-on.
	if got := announceGuildFor(nil, "111"); !got.Enabled || got.TTL != defaultTTL {
		t.Errorf("nil core: %+v, want default-on with %v TTL", got, defaultTTL)
	}
}

// TestAnnounceGuildForNegativeTTL pins that a nonsensical ttl_seconds never
// produces a zero or negative window (an expired-on-arrival draft would make
// /announce unusable with a typo'd config).
func TestAnnounceGuildForNegativeTTL(t *testing.T) {
	core := &corecfg.Config{}
	core.Announce = corecfg.AnnounceConfig{Guilds: map[string]corecfg.AnnounceGuild{
		"111": {TTLSeconds: -5},
	}}
	if got := announceGuildFor(core, "111"); got.TTL != defaultTTL {
		t.Errorf("negative TTL = %v, want the %v default", got.TTL, defaultTTL)
	}
}
