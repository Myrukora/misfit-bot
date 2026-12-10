package announce

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/disgoorg/snowflake/v2"

	corecfg "github.com/misfit/bot/config"
	"github.com/misfit/bot/modules"
)

// The announce builtin implements modules.WebConfigurable: the dashboard
// renders these fields automatically in the per-guild settings panel and
// routes writes through guildAPIGuard (session + manage rights + CSRF).
// Channel/role/user fields get entity pickers for free; multi fields are
// joined with newlines over the wire.

// ttlMinSeconds / ttlMaxSeconds bound the lifetime knob. The module owns the
// validation too, not just the schema hints.
const (
	ttlMinSeconds = 30
	ttlMaxSeconds = 3600
)

func floatPtr(v float64) *float64 { return &v }

func (m *AnnounceModule) WebConfigSchema() []modules.ConfigField {
	guild := func(key, label, help, typ string) modules.ConfigField {
		return modules.ConfigField{
			Key:         key,
			Label:       label,
			Help:        help,
			Type:        typ,
			Scope:       "guild",
			GuildScoped: true,
		}
	}
	fields := []modules.ConfigField{
		guild("enabled", "Announcements", "Allow /announce in this server.", modules.FieldTypeToggle),
		guild("allow_everyone", "Allow @everyone pings", "Let forwarded announcements ping @everyone. Invokers still need the Mention @everyone permission.", modules.FieldTypeToggle),
		guild("audit_channel", "Audit channel", "Post an embed for every sent announcement to this channel.", modules.FieldTypeChannel),
		guild("suppress_embeds", "Suppress embeds",
			"Drop embeds copied from the staff message and stop link previews on forwards. Empty posts read clean without preview cards.",
			modules.FieldTypeToggle),
	}
	ttl := guild("ttl_seconds", "Draft lifetime (seconds)", "How long an armed or captured draft waits before it expires.", modules.FieldTypeNumber)
	ttl.Min = floatPtr(ttlMinSeconds)
	ttl.Max = floatPtr(ttlMaxSeconds)
	ttl.Step = floatPtr(30)
	fields = append(fields, ttl)
	// Allowlists render as text fields, not pickers: the generic panel's
	// role/user pickers are single-select and a single-select write would
	// replace (and silently truncate) the whole list. Comma or newline
	// separated IDs match the leveling ignored-channels precedent, and
	// WebSetConfig parses both separators and dedupes.
	fields = append(fields,
		modules.ConfigField{
			Key: "allow_users", Label: "Allowed users",
			Help:        "User IDs allowed to run /announce, comma or newline separated. Empty means no restriction.",
			Type:        modules.FieldTypeText,
			Scope:       "guild",
			GuildScoped: true,
		},
		modules.ConfigField{
			Key: "allow_roles", Label: "Allowed roles",
			Help:        "Role IDs allowed to run /announce, comma or newline separated. Empty means no restriction.",
			Type:        modules.FieldTypeText,
			Scope:       "guild",
			GuildScoped: true,
		},
	)
	return fields
}

// WebGetConfig returns the guild's current announce settings as strings.
// The module is per-guild only, so the global view has nothing to show.
func (m *AnnounceModule) WebGetConfig(guildID string) (map[string]string, error) {
	if guildID == "" {
		return map[string]string{}, nil
	}
	s := announceGuildFor(m.core, guildID)
	return map[string]string{
		"enabled":         strconv.FormatBool(s.Enabled),
		"allow_everyone":  strconv.FormatBool(s.AllowEveryone),
		"audit_channel":   s.AuditChannel,
		"suppress_embeds": strconv.FormatBool(s.SuppressEmbeds),
		"ttl_seconds":     strconv.Itoa(int(s.TTL.Seconds())),
		"allow_users":     strings.Join(s.AllowUsers, "\n"),
		"allow_roles":     strings.Join(s.AllowRoles, "\n"),
	}, nil
}

// splitIDs splits a multi-picker value (newline or comma joined) into
// trimmed IDs.
func splitIDs(value string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == ',' }) {
		out = append(out, strings.TrimSpace(part))
	}
	return out
}

// validIDString is the strict snowflake gate: no "0", no "null", no garbage.
func validIDString(s string) bool {
	id, err := snowflake.Parse(s)
	return err == nil && id != 0 && id.String() == s
}

// WebSetConfig validates one field write and persists it through
// config.SetAnnounceGuild (which saves config.yml and restores the previous
// entry when the save fails).
func (m *AnnounceModule) WebSetConfig(guildID, key, value string) error {
	if guildID == "" {
		return fmt.Errorf("this setting is per-guild; pick a guild")
	}
	if m.core == nil {
		return fmt.Errorf("core config unavailable")
	}
	// Start from the current effective entry so untouched fields round-trip.
	s := announceGuildFor(m.core, guildID)
	g := corecfg.AnnounceGuild{
		Enabled:        boolPtr(s.Enabled),
		AllowEveryone:  s.AllowEveryone,
		AuditChannel:   s.AuditChannel,
		TTLSeconds:     int(s.TTL.Seconds()),
		AllowUsers:     append([]string(nil), s.AllowUsers...),
		AllowRoles:     append([]string(nil), s.AllowRoles...),
		SuppressEmbeds: s.SuppressEmbeds,
	}
	switch key {
	case "enabled":
		b, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("enabled: want true or false")
		}
		g.Enabled = boolPtr(b)
	case "allow_everyone":
		b, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("allow_everyone: want true or false")
		}
		g.AllowEveryone = b
	case "suppress_embeds":
		b, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("suppress_embeds: want true or false")
		}
		g.SuppressEmbeds = b
	case "audit_channel":
		v := strings.TrimSpace(value)
		if v != "" && !validIDString(v) {
			return fmt.Errorf("audit channel: invalid channel ID")
		}
		g.AuditChannel = v
	case "ttl_seconds":
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("ttl seconds: want a number")
		}
		if n != 0 && (n < ttlMinSeconds || n > ttlMaxSeconds) {
			return fmt.Errorf("ttl seconds: want %d-%d (or 0 for the default)", ttlMinSeconds, ttlMaxSeconds)
		}
		g.TTLSeconds = n
	case "allow_users", "allow_roles":
		ids := splitIDs(value)
		seen := map[string]bool{}
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			if id == "" {
				continue
			}
			if !validIDString(id) {
				return fmt.Errorf("%s: invalid user ID %q", key, id)
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
		if key == "allow_users" {
			g.AllowUsers = out
		} else {
			g.AllowRoles = out
		}
	default:
		return fmt.Errorf("unknown config key: %s", key)
	}
	return m.core.SetAnnounceGuild(guildID, g)
}

func boolPtr(b bool) *bool { return &b }
