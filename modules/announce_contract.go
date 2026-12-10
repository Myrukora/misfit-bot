package modules

// AnnounceRecord is one forwarded announcement as stored for the dashboard
// history tab. Body is truncated at store time and the store file is
// encrypted at rest (securefile) because records carry message content.
type AnnounceRecord struct {
	ID         int      `json:"id"`
	GuildID    string   `json:"guild_id"`
	ChannelID  string   `json:"channel_id"`
	TargetID   string   `json:"target_id"`
	AuthorID   string   `json:"author_id"`
	AuthorName string   `json:"author_name"`
	Timestamp  string   `json:"timestamp"` // RFC3339 UTC
	MessageIDs []string `json:"message_ids"`
	Body       string   `json:"body"`
	// BodyDisplay is body with mention tokens replaced by the display names
	// that were resolvable at send time. Empty on records written before
	// mention resolution existed; consumers fall back to Body.
	BodyDisplay string `json:"body_display,omitempty"`
	Everyone    bool   `json:"everyone"`
}

// AnnounceAdmin is the dashboard-facing surface of the announce builtin.
// The dashboard resolves it through the module manager and serves it at
// GET /api/guilds/<gid>/announce/history behind guildAPIGuard.
type AnnounceAdmin interface {
	// AnnounceHistory returns the guild's recent sends, newest first.
	AnnounceHistory(guildID string) []AnnounceRecord
}
