package announce

import (
	"time"

	corecfg "github.com/misfit/bot/config"
)

// defaultTTL is both the armed window and the confirm window when the guild
// config leaves ttl_seconds unset (0 or negative).
const defaultTTL = 300 * time.Second

// guildSettings is the effective per-guild configuration with every default
// resolved: the feature is on unless explicitly disabled, @everyone is off,
// no audit channel, embeds not suppressed, and empty allowlists mean "no
// restriction" (never deny-all).
type guildSettings struct {
	Enabled        bool
	AllowEveryone  bool
	AuditChannel   string
	SuppressEmbeds bool
	TTL            time.Duration
	AllowUsers     []string
	AllowRoles     []string
}

// announceGuildFor resolves one guild's effective settings from the core
// config, read live so dashboard writes apply without a restart. A guild with
// no entry, or an entry with no enabled key, is ENABLED: Enabled is a *bool so
// an absent key and an explicit false stay distinguishable, and only the
// explicit false turns the feature off.
func announceGuildFor(core *corecfg.Config, guildID string) guildSettings {
	s := guildSettings{Enabled: true, TTL: defaultTTL}
	if core == nil {
		return s
	}
	g, ok := core.GetAnnounce().Guilds[guildID]
	if !ok {
		return s
	}
	if g.Enabled != nil {
		s.Enabled = *g.Enabled
	}
	s.AllowEveryone = g.AllowEveryone
	s.AuditChannel = g.AuditChannel
	s.SuppressEmbeds = g.SuppressEmbeds
	if g.TTLSeconds > 0 {
		s.TTL = time.Duration(g.TTLSeconds) * time.Second
	}
	s.AllowUsers = g.AllowUsers
	s.AllowRoles = g.AllowRoles
	return s
}
