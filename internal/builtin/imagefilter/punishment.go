package imagefilter

import (
	"errors"
	"fmt"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/embed"
)

// punishment.go — REST actions + log embeds, ported from the Python module:
//   - delete the message UNLESS (punishment == none AND delete_on_none == false)
//   - mute = timeout (communication_disabled_until = now + mute_duration)
//   - kick = RemoveMember; ban = AddBan with 1 day of message deletion
//   - immunity BEFORE acting: guild owner, or author's top role ≥ bot's top role
//   - REST failures go to the log channel as a red embed, never to the
//     detection channel; terminal log always
//   - detection log embed carries score + channel + the image (proxy_url)
//   - a delete finding the message ALREADY GONE (10008) is not a failure:
//     staff, another bot or the author got there first. The detection is
//     still recorded, with an accurate note instead of a misleading
//     "no permission" warning about a message that no longer exists.

// deleteState classifies the outcome of the message delete.
type deleteState int

const (
	deleteSucceeded   deleteState = iota // deleted by us, or no delete configured
	deleteAlreadyGone                    // 10008: someone else deleted it first
	deleteFailed                         // our delete errored (permissions, etc.)
)

// isUnknownMessageErr reports whether err is Discord's 10008 "Unknown
// Message" — the message was already deleted. Same check the tickets module
// uses (tickets/logchan.go).
func isUnknownMessageErr(err error) bool {
	var rerr *rest.Error
	return errors.As(err, &rerr) && rerr.Code == rest.JSONErrorCodeUnknownMessage
}

// deleteNote describes a delete outcome that differs from the happy path (we
// deleted the message ourselves), for the log embed. Empty when there is
// nothing to explain. Error text goes in backticks, matching the failure
// embed's **Error:** convention.
func deleteNote(state deleteState, err error) string {
	switch state {
	case deleteAlreadyGone:
		return "already deleted"
	case deleteFailed:
		return fmt.Sprintf("delete FAILED: `%v`", err)
	default:
		return ""
	}
}

// executePunishment runs the configured actions for one detected message.
// Called on the manager worker (slow REST calls are fine there).
func (m *ImageFilterModule) executePunishment(j job, score float64, settings GuildConfig) {
	// Delete rule first (independent of punishment).
	shouldDelete := true
	if settings.Punishment == PunishNone && !settings.DeleteOnNone {
		shouldDelete = false
	}
	state := deleteSucceeded
	var deleteErr error
	if shouldDelete {
		if err := m.ctx.Rest.DeleteMessage(parseSnowflake(j.channelID), parseSnowflake(j.messageID)); err != nil {
			if isUnknownMessageErr(err) {
				// Already gone — which IS the goal. Record the detection
				// with an accurate note; the punishment still stands.
				state = deleteAlreadyGone
				m.ctx.Logger.Info("imagefilter: message %s in guild %s was already deleted", j.messageID, j.guildID)
			} else {
				state = deleteFailed
				deleteErr = err
				m.ctx.Logger.Warn("imagefilter: could not delete message in guild %s: %v", j.guildID, err)
			}
		}
	}

	action := "None"
	var failure error

	if settings.Punishment != PunishNone {
		if m.isImmune(j.guildID, j.authorID) {
			action = fmt.Sprintf("Failed (%s): User Hierarchy/Owner", settings.Punishment)
		} else {
			switch settings.Punishment {
			case PunishKick:
				err := m.ctx.Rest.RemoveMember(parseSnowflake(j.guildID), parseSnowflake(j.authorID))
				if err != nil {
					failure = err
					action = fmt.Sprintf("Failed (%s): %v", settings.Punishment, err)
				} else {
					action = "Kicked"
				}
			case PunishBan:
				err := m.ctx.Rest.AddBan(parseSnowflake(j.guildID), parseSnowflake(j.authorID), 24*time.Hour)
				if err != nil {
					failure = err
					action = fmt.Sprintf("Failed (%s): %v", settings.Punishment, err)
				} else {
					action = "Banned"
				}
			case PunishMute:
				until := time.Now().UTC().Add(time.Duration(settings.MuteDuration) * time.Second)
				mu := discord.MemberUpdate{}
				mu.CommunicationDisabledUntil = omit.NewPtr(until)
				_, err := m.ctx.Rest.UpdateMember(parseSnowflake(j.guildID), parseSnowflake(j.authorID), mu)
				if err != nil {
					failure = err
					action = fmt.Sprintf("Failed (%s): %v", settings.Punishment, err)
				} else {
					action = fmt.Sprintf("Muted (%ds)", settings.MuteDuration)
				}
			}
		}
	} else if shouldDelete {
		switch state {
		case deleteAlreadyGone:
			action = "Already Deleted (No Punishment)"
		case deleteFailed:
			action = "Delete Failed (No Punishment)"
		default:
			action = "Message Deleted (No Punishment)"
		}
	}

	if failure != nil {
		detail := fmt.Sprintf("**Punishment:** %s (FAILED)\n**Error:** `%v`", settings.Punishment, failure)
		if note := deleteNote(state, deleteErr); note != "" {
			detail += "\n**Message:** " + note
		}
		m.logPunishment(j, settings, score, "❌ Image spam punishment failed", detail, "failure log")
		return
	}
	detail := fmt.Sprintf("**Action:** %s", action)
	// The action line is about the punishment; surface a delete outcome
	// that differs from the happy path separately, so staff see the whole
	// picture. (With no punishment the action line already carries it.)
	if note := deleteNote(state, deleteErr); note != "" && settings.Punishment != PunishNone {
		detail += "\n**Message:** " + note
	}
	m.logPunishment(j, settings, score, "🛑 Image spam detected", detail, "detection log")
}

// isImmune: guild owner always; otherwise the author is immune when their top
// role position ≥ the bot's top role position (hierarchy). Cache-friendly:
// reads through the bot adapter's cache, falls back to REST once.
func (m *ImageFilterModule) isImmune(guildID, authorID string) bool {
	if guildID == "" || authorID == "" {
		return false
	}
	gid := parseSnowflake(guildID)
	uid := parseSnowflake(authorID)

	// Guild owner (cached via adapter). A cache miss falls back to REST once:
	// an empty/evicted guild cache must never let the owner be punished.
	owner := m.ctx.Bot.GetGuildOwnerID(guildID)
	if owner == "" && m.ctx.Rest != nil {
		if guild, err := m.ctx.Rest.GetGuild(gid, false); err == nil && guild != nil && guild.OwnerID != 0 {
			owner = guild.OwnerID.String()
		}
	}
	if owner != "" && owner == authorID {
		return true
	}

	// Role hierarchy: author's top role vs bot's top role.
	botID := m.ctx.Bot.GetSelfUserID()
	if botID == "" || botID == authorID {
		return false
	}
	botTop := m.topRolePosition(gid, parseSnowflake(botID))
	userTop := m.topRolePosition(gid, uid)
	return userTop >= botTop && botTop >= 0
}

// topRolePosition resolves a member's highest role position via cache, with a
// REST fallback; -1 when unknown (unknown → not immune).
func (m *ImageFilterModule) topRolePosition(gid, uid snowflake.ID) int {
	if member := m.ctx.Bot.GetCachedMember(gid.String(), uid.String()); member != nil && len(member.RoleIDs) > 0 {
		top := -1
		for _, rid := range member.RoleIDs {
			if role := m.ctx.Bot.GetCachedRole(gid.String(), rid.String()); role != nil {
				if int(role.Position) > top {
					top = int(role.Position)
				}
			}
		}
		if top >= 0 {
			return top
		}
	}
	// REST fallback (rare: uncached author).
	roles, err := m.ctx.Rest.GetRoles(gid)
	if err != nil {
		return -1
	}
	pos := map[snowflake.ID]int{}
	for _, r := range roles {
		pos[r.ID] = int(r.Position)
	}
	member, err := m.ctx.Rest.GetMember(gid, uid)
	if err != nil || member == nil {
		return -1
	}
	top := -1
	for _, rid := range member.RoleIDs {
		if p, ok := pos[rid]; ok && p > top {
			top = p
		}
	}
	return top
}

// logPunishment posts one punishment log embed (detection or failure) to the
// guild's configured log channel; a no-op when no channel is configured.
// kind only labels the log line (the old code had two near-identical senders).
func (m *ImageFilterModule) logPunishment(j job, settings GuildConfig, score float64, title, detail, kind string) {
	if settings.LogChannel == "" {
		return
	}
	e := embed.New().
		WithTitle(title).
		WithDescription(fmt.Sprintf(
			"**User:** <@%s>\n%s\n**Similarity Score:** `%.4f`\n**Channel:** <#%s>",
			j.authorID, detail, score, j.channelID)).
		WithColor(embed.ColorError).
		WithTimestamp(time.Now())
	if j.imageURL != "" {
		e = e.WithImage(j.imageURL)
	}
	e = e.WithFooterText("OpenAI CLIP Analysis (ONNX CPU)")
	_, err := m.ctx.Rest.CreateMessage(parseSnowflake(settings.LogChannel), discord.MessageCreate{
		Embeds: []discord.Embed{e},
	})
	if err != nil {
		m.ctx.Logger.Error("imagefilter: failed to send %s to %s: %v", kind, settings.LogChannel, err)
	}
}

// parseSnowflake parses a string ID; 0 on garbage (REST then errors and we log).
func parseSnowflake(s string) snowflake.ID {
	id, _ := snowflake.Parse(s)
	return id
}
