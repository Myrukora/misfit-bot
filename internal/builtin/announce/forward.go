package announce

import (
	"bytes"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// allowedMentionsFor is the mention policy builder (plan sections 2.1 and 4,
// Task 9): roles and users always parse; the everyone bucket, which covers
// both @everyone and @here, parses only when the content carries a ping
// token, the guild flag is on, AND the invoker still has the capability at
// Send time. Otherwise the forward goes inert: the text stays, no ping
// fires.
func allowedMentionsFor(hasPing, flagOn, canPing bool) *discord.AllowedMentions {
	parse := []discord.AllowedMentionType{
		discord.AllowedMentionTypeRoles,
		discord.AllowedMentionTypeUsers,
	}
	if hasPing && flagOn && canPing {
		parse = append(parse, discord.AllowedMentionTypeEveryone)
	}
	return &discord.AllowedMentions{Parse: parse}
}

// forwardEmbeds picks the embeds the forward will actually post. Suppress
// embeds drops the ones captured from the source message; the returned count
// is what the confirm and sent embeds report as dropped, so a staff member
// never sees a silent difference between their draft and the post.
//
// The captured embeds are explicit payload, not generated link previews, so
// MessageFlagSuppressEmbeds alone would leave them fully visible: dropping
// them from the send is the only thing that actually removes them.
func forwardEmbeds(d *draft, suppress bool) (embeds []discord.Embed, dropped int) {
	if suppress && len(d.embeds) > 0 {
		return nil, len(d.embeds)
	}
	return d.embeds, 0
}

// sendDraft forwards a captured draft to the target channel (plan section
// 4). Order: fresh capability + bot-permission re-checks, defer, build,
// send, flip to sent, edit the lifecycle embed, audit.
func (m *AnnounceModule) sendDraft(e *events.ComponentInteractionCreate, d *draft) {
	settings := announceGuildFor(m.core, d.guildID)

	// Fresh capability re-read at Send (plan section 2.1): perms can change
	// mid-window, and Send honors the fresh value.
	canPing := m.ctx.Bot.GetUserPermissions(d.authorID, d.guildID).Has(discord.PermissionMentionEveryone)

	// Bot post-permission re-check on the target (plan section 4): perms can
	// change between arm and send.
	targetCh := m.ctx.Bot.GetCachedChannel(d.targetID)
	if targetCh == nil {
		respondErr(e, "I can't verify the target channel right now.")
		return
	}
	if !botCanPostIn(m.botChannelPerms(targetCh)) {
		respondErr(e, announceError(gateBotTarget, d.targetID))
		return
	}

	// Defer now: attachment re-upload and the forward can outlast the
	// 3-second interaction window. Failures after this point answer via an
	// ephemeral followup (respondErr is spent once deferred).
	e.DeferUpdateMessage()

	pingFired := d.hasPing && settings.AllowEveryone && canPing
	embeds, dropped := forwardEmbeds(d, settings.SuppressEmbeds)
	mc := discord.MessageCreate{
		Content:         d.content,
		Embeds:          embeds,
		AllowedMentions: allowedMentionsFor(d.hasPing, settings.AllowEveryone, canPing),
	}
	if len(d.stickerIDs) > 0 {
		mc = mc.WithStickers(d.stickerIDs...)
	}
	if settings.SuppressEmbeds {
		// Also stops Discord from generating previews for bare URLs in the
		// content; the captured embeds were dropped above.
		mc = mc.WithSuppressEmbeds(true)
	}
	for _, f := range d.files {
		mc.Files = append(mc.Files, discord.NewFile(f.name, "", bytes.NewReader(f.data)))
	}

	// Same-channel skip (plan section 4): the draft is already live in the
	// target, so there is nothing to re-post. The jump link points at the
	// source message.
	sameChannel := d.targetID == d.channelID
	sentID := d.sourceMsgID
	if !sameChannel {
		targetID, err := snowflake.Parse(d.targetID)
		if err != nil {
			m.sendFail(e, d, "I can't post in <#"+d.targetID+">.", false)
			return
		}
		sent, err := m.ctx.Rest.CreateMessage(targetID, mc)
		if err != nil {
			m.journal("send-failed", d, "", pingFired)
			m.sendFail(e, d, "I couldn't post in <#"+d.targetID+">.", pingFired)
			return
		}
		sentID = sent.ID
	}

	// Flip to sent and drop the draft; the lifecycle embed keeps the jump
	// link as the permanent record.
	now := time.Now().UTC()
	m.mu.Lock()
	if d.state.terminal() {
		m.mu.Unlock()
		return
	}
	d.state = draftSent
	d.updatedAt = now
	delete(m.drafts, draftKey(d.guildID, d.channelID, d.authorID))
	m.mu.Unlock()

	guildID, _ := snowflake.Parse(d.guildID)
	targetID, _ := snowflake.Parse(d.targetID)
	jumpURL := discord.MessageURL(guildID, targetID, sentID)
	if sameChannel {
		dropped = 0
	}
	m.editLifecycleEmbed(d, sentEmbed(d, jumpURL, sameChannel, dropped), nil)
	m.journal("sent", d, sentID.String(), pingFired)
	m.publishAudit(d, jumpURL, pingFired)
	m.recordHistory(d, sentID, pingFired)
}

// sendFail tells the presser why the send did not go through, after the
// interaction was already deferred. The draft stays captured and retryable.
func (m *AnnounceModule) sendFail(e *events.ComponentInteractionCreate, d *draft, msg string, everyoneFired bool) {
	if m.ctx != nil && m.ctx.Rest != nil {
		if _, err := m.ctx.Rest.CreateFollowupMessage(e.Client().ApplicationID, e.Token(), discord.MessageCreate{
			Embeds: []discord.Embed{announceErrorEmbed(msg)},
			Flags:  discord.MessageFlagEphemeral,
		}); err == nil {
			return
		}
	}
	m.journal("send-feedback-failed", d, "", everyoneFired)
}
