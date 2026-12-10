package announce

import (
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

// registerButtons wires the lifecycle button router (plan section 3). The
// hook is shared with other modules, so foreign custom_id prefixes are
// ignored and every press is panic-guarded (tickets pattern).
func (m *AnnounceModule) registerButtons() {
	m.ctx.Events.AddComponentInteraction(func(e *events.ComponentInteractionCreate) {
		defer func() {
			if r := recover(); r != nil {
				m.ctx.Logger.Error("Announce: panic in button handler: %v", r)
			}
		}()
		m.onButton(e)
	})
}

// onButton routes announce:<action> presses. The draft key (the presser's
// own guild, channel and user) IS the token; custom_ids carry the action
// only (plan section 3). Author restriction falls out of the key: a
// non-author press finds no draft under their own key and is told so.
func (m *AnnounceModule) onButton(e *events.ComponentInteractionCreate) {
	if !m.isLoaded() || e == nil {
		return
	}
	cid, ok := e.Data.(discord.ButtonInteractionData)
	if !ok {
		return // selects and modals are not ours
	}
	customID := cid.CustomID()
	if !strings.HasPrefix(customID, "announce:") {
		return
	}
	action := strings.TrimPrefix(customID, "announce:")

	guildID := ""
	if gid := e.GuildID(); gid != nil {
		guildID = gid.String()
	}
	channelID := e.Message.ChannelID.String()
	now := time.Now().UTC()

	d, found := m.getDraft(guildID, channelID, e.User().ID.String(), now)
	switch {
	case !found:
		// Either a stale embed or a non-author press. Distinguish by
		// scanning the channel for a live draft.
		if _, live := m.findLiveDraftInChannel(guildID, channelID); live {
			respondErr(e, "Only the author can use these buttons.")
		} else {
			respondErr(e, "This announcement is no longer active.")
		}
		return
	case d.state == draftExpired:
		m.editLifecycleEmbed(d, terminalEmbed(terminalTitle(draftExpired), d.guildName), nil)
		m.journal("expired", d, "", false)
		return
	case d.lifecycleID != 0 && d.lifecycleID != e.Message.ID:
		// The draft was re-armed: this embed belongs to a superseded
		// lifecycle message.
		respondErr(e, "This announcement is no longer active.")
		return
	}

	switch action {
	case "cancel":
		if d.state != draftArmed {
			respondErr(e, "This announcement is no longer active.")
			return
		}
		m.finishTerminal(e, d, draftCancelled)
	case "discard":
		if d.state != draftCaptured {
			respondErr(e, "This announcement is no longer active.")
			return
		}
		m.finishTerminal(e, d, draftDiscarded)
	case "send":
		if d.state != draftCaptured {
			respondErr(e, "This announcement is no longer active.")
			return
		}
		m.sendDraft(e, d)
	default:
		// Unknown action: ignore (forward-compatible).
	}
}

// finishTerminal flips a draft to a terminal "nothing was sent" state,
// acknowledges the press, edits the lifecycle embed, and journals (plan
// section 3). A double press is a no-op: the store no longer holds the
// draft.
func (m *AnnounceModule) finishTerminal(e *events.ComponentInteractionCreate, d *draft, state draftState) {
	now := time.Now().UTC()
	m.mu.Lock()
	if d.state.terminal() {
		m.mu.Unlock()
		return
	}
	d.state = state
	d.updatedAt = now
	delete(m.drafts, draftKey(d.guildID, d.channelID, d.authorID))
	m.mu.Unlock()

	e.Acknowledge()
	m.editLifecycleEmbed(d, terminalEmbed(terminalTitle(state), d.guildName), nil)
	m.journal(state.String(), d, "", false)
}

// respondErr answers the press with an ephemeral error embed. Used before
// any defer, so the response doubles as the interaction acknowledgement
// (tickets pattern).
func respondErr(e *events.ComponentInteractionCreate, msg string) {
	_ = e.CreateMessage(discord.MessageCreate{
		Embeds: []discord.Embed{announceErrorEmbed(msg)},
		Flags:  discord.MessageFlagEphemeral,
	})
}
