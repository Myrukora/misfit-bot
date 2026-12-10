package announce

import (
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/embed"
)

// auditBodyLimit truncates the draft body in the audit-channel embed
// (plan section 6: "~1000").
const auditBodyLimit = 1000

// truncateRunes caps s at n runes, marking the cut with "...". Rune-safe:
// it never splits a multi-byte character.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// journal writes the always-on audit line (plan section 7), mirroring the
// format other builtins log. outcome is the terminal state name.
func (m *AnnounceModule) journal(outcome string, d *draft, sentID string, everyoneFired bool) {
	if m.ctx == nil || m.ctx.Logger == nil {
		return
	}
	m.ctx.Logger.Info("announce: %s guild=%s from=<#%s> to=<#%s> by=%s everyone=%v msg=%s",
		outcome, d.guildID, d.channelID, d.targetID, d.authorID, everyoneFired, sentID)
}

// mentionsValue renders the audit Mentions field: the roles the source
// message pinged and whether the @everyone bucket actually fired.
func mentionsValue(pingedRoles []snowflake.ID, hasPing bool, everyoneFired bool) string {
	parts := []string{}
	if len(pingedRoles) == 0 {
		parts = append(parts, "roles: none")
	} else {
		ids := make([]string, 0, len(pingedRoles))
		for _, r := range pingedRoles {
			ids = append(ids, "<@&"+r.String()+">")
		}
		parts = append(parts, "roles: "+strings.Join(ids, ", "))
	}
	switch {
	case !hasPing:
		parts = append(parts, "@everyone: not present")
	case everyoneFired:
		parts = append(parts, "@everyone: fired")
	default:
		parts = append(parts, "@everyone: inert")
	}
	return strings.Join(parts, "; ")
}

// auditEmbed builds the optional audit-channel embed (plan sections 6 and
// 7). jumpURL points at the forwarded message (or the source message on the
// same-channel skip).
func auditEmbed(d *draft, jumpURL string, everyoneFired bool) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Announcement sent").
		WithColor(embed.ColorDefault).
		WithTimestamp(time.Now().UTC()).
		AddFields(
			discord.EmbedField{Name: "Author", Value: d.authorName + " · " + d.authorID},
			discord.EmbedField{Name: "From", Value: "<#" + d.channelID + ">"},
			discord.EmbedField{Name: "To", Value: "<#" + d.targetID + ">"},
			discord.EmbedField{Name: "Mentions", Value: mentionsValue(d.pingedRoles, d.hasPing, everyoneFired)},
			discord.EmbedField{Name: "Message", Value: "[Jump](" + jumpURL + ")"},
			discord.EmbedField{Name: "Body", Value: truncateRunes(d.content, auditBodyLimit)},
		)
	if d.guildName != "" {
		e = e.WithFooter(d.guildName, "")
	}
	return e
}

// publishAudit posts the audit-channel embed when the guild configured one.
// Failures are journal-logged, never surfaced to the staff channel: the
// announcement itself already went out.
func (m *AnnounceModule) publishAudit(d *draft, jumpURL string, everyoneFired bool) {
	settings := announceGuildFor(m.core, d.guildID)
	if settings.AuditChannel == "" {
		return
	}
	chID, err := snowflake.Parse(settings.AuditChannel)
	if err != nil {
		m.journal("audit-channel-unparseable", d, "", everyoneFired)
		return
	}
	if m.ctx == nil || m.ctx.Rest == nil {
		return
	}
	if _, err := m.ctx.Rest.CreateMessage(chID, discord.MessageCreate{
		Embeds: []discord.Embed{auditEmbed(d, jumpURL, everyoneFired)},
	}); err != nil {
		m.journal("audit-post-failed", d, "", everyoneFired)
	}
}
