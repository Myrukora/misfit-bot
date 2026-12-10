package announce

import (
	"strconv"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/embed"
)

// colorTerminal is the gray the plan reserves for terminal states
// (cancelled, discarded, expired). It is deliberately NOT the embed package's
// ColorDark: the plan pins 0x95A5A6.
const colorTerminal = 0x95A5A6

// ── Lifecycle embeds (house voice, plan section 6) ────────────────────────
//
// Conventions: guild-name footer, timestamp, no emoji, no em dashes, target
// rendered as <#id>. Buttons live in the components, never the embed.

// armedEmbed is the Armed state: the staff posts their message in this
// channel and the Cancel button ends the flow.
func armedEmbed(d *draft, extra ...discord.EmbedField) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Announcement").
		WithDescription("Post the message in this channel to send it to <#" + d.targetID + ">.").
		WithColor(embed.ColorDefault).
		WithTimestamp(time.Now().UTC())
	if len(extra) > 0 {
		e = e.AddFields(extra...)
	}
	if d.guildName != "" {
		e = e.WithFooter(d.guildName, "")
	}
	return e
}

// capturedEmbed is the CAPTURED state: confirm before the forward, with the
// @everyone/poll warnings when they apply.
func capturedEmbed(d *draft) discord.Embed {
	e := discord.NewEmbed().
		WithTitle("Confirm announcement").
		WithDescription("Send to <#" + d.targetID + ">?").
		WithColor(embed.ColorDefault).
		WithTimestamp(time.Now().UTC())
	if d.note != "" {
		e = e.AddFields(discord.EmbedField{Name: "Mentions", Value: d.note})
	}
	if len(d.embeds) > 0 && d.suppressEmbeds {
		e = e.AddFields(discord.EmbedField{
			Name:  "Embeds",
			Value: embedCount(len(d.embeds)) + " will not be sent: embeds are off on this server.",
		})
	}
	if d.hasPoll {
		e = e.AddFields(discord.EmbedField{Name: "Poll", Value: "Polls cannot be forwarded and will be dropped."})
	}
	if d.guildName != "" {
		e = e.WithFooter(d.guildName, "")
	}
	return e
}

// embedCount phrases how many captured embeds a send will drop, agreeing with
// the number it prints.
func embedCount(n int) string {
	if n == 1 {
		return "1 embed"
	}
	return strconv.Itoa(n) + " embeds"
}

// sentEmbed is the SENT state: jump link to the forwarded message. On the
// same-channel skip the message was already live in the target, so the
// description says "Already in" and the jump points at the source message.
// dropped counts the captured embeds left out of the post.
func sentEmbed(d *draft, jumpURL string, sameChannel bool, dropped int) discord.Embed {
	desc := "Posted to <#" + d.targetID + ">."
	if sameChannel {
		desc = "Already in <#" + d.targetID + ">."
	}
	e := discord.NewEmbed().
		WithTitle("Announcement sent").
		WithDescription(desc).
		WithColor(embed.ColorSuccess).
		WithTimestamp(time.Now().UTC()).
		AddFields(discord.EmbedField{Name: "Message", Value: "[Jump](" + jumpURL + ")"})
	if dropped > 0 {
		e = e.AddFields(discord.EmbedField{
			Name:  "Embeds",
			Value: embedCount(dropped) + " not sent: embeds are off on this server.",
		})
	}
	if d.guildName != "" {
		e = e.WithFooter(d.guildName, "")
	}
	return e
}

// terminalEmbed is the shared shape of cancelled/discarded/expired: gray,
// "Nothing was sent.", no buttons.
func terminalEmbed(title, guildName string) discord.Embed {
	e := discord.NewEmbed().
		WithTitle(title).
		WithDescription("Nothing was sent.").
		WithColor(colorTerminal).
		WithTimestamp(time.Now().UTC())
	if guildName != "" {
		e = e.WithFooter(guildName, "")
	}
	return e
}

// announceErrorEmbed renders an ephemeral refusal (plan section 6: plain, no
// emoji, no em dash).
func announceErrorEmbed(msg string) discord.Embed {
	return discord.NewEmbed().
		WithTitle("Announcement").
		WithDescription(msg).
		WithColor(embed.ColorError)
}

// ── Buttons ───────────────────────────────────────────────────────────────
//
// custom_id scheme (plan section 3): action only, "announce:<action>". The
// draft key (guild|channel|author of the presser) IS the token.

func cancelRow() []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(discord.ButtonComponent{
		Style:    discord.ButtonStyleSecondary,
		Label:    "Cancel",
		CustomID: "announce:cancel",
	})}
}

func confirmRow() []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(
		discord.ButtonComponent{
			Style:    discord.ButtonStyleSuccess,
			Label:    "Send",
			CustomID: "announce:send",
		},
		discord.ButtonComponent{
			Style:    discord.ButtonStyleDanger,
			Label:    "Discard",
			CustomID: "announce:discard",
		},
	)}
}

// ── Warning strings (pure, plan sections 2.1 and 6) ───────────────────────

// everyoneWarning renders the confirm-embed warning for a draft whose content
// carries an @everyone or @here token. The server-level flag is checked
// first, then the invoker capability.
func everyoneWarning(hasPing, flagOn, canPing bool) string {
	if !hasPing {
		return ""
	}
	if !flagOn {
		return "@everyone is off on this server. It will not ping."
	}
	if !canPing {
		return "@everyone will not ping: you don't have the permission."
	}
	return "This will ping @everyone."
}

// editLifecycleEmbed edits the draft's lifecycle message in place via REST
// (the repo's proven pattern). A nil components argument removes the
// buttons. A failed edit is journal-logged, never surfaced: the draft state
// already moved on, and a stale embed refuses further presses through the
// store/lifecycleID checks.
func (m *AnnounceModule) editLifecycleEmbed(d *draft, e discord.Embed, components []discord.LayoutComponent) {
	chID, err := snowflake.Parse(d.channelID)
	if err != nil || m.ctx == nil || m.ctx.Rest == nil || d.lifecycleID == 0 {
		return
	}
	if components == nil {
		components = []discord.LayoutComponent{}
	}
	update := discord.MessageUpdate{
		Embeds:     &[]discord.Embed{e},
		Components: &components,
	}
	if _, err := m.ctx.Rest.UpdateMessage(chID, d.lifecycleID, update); err != nil {
		m.journal("embed-edit-failed", d, "", false)
	}
}
