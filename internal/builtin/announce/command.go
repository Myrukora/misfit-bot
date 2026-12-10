package announce

import (
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/commands"
)

// announceCommand arms the capture flow (plan section 2.2): run the gates,
// snapshot the invoker's capability, create the armed draft, and post the
// Armed lifecycle embed with the Cancel button in the command channel.
// Re-running while armed replaces the prior draft (putDraft semantics).
func (m *AnnounceModule) announceCommand(ctx *commands.Context) error {
	if !m.isLoaded() {
		return nil
	}
	if ctx.GuildID == "" {
		return ctx.Respond(announceErrorEmbed("Announcements only work in servers."))
	}
	if ctx.RespondMessage == nil {
		// MCP/virtual dispatch: no components, no lifecycle embed.
		return ctx.Respond(announceErrorEmbed("Run /announce from Discord."))
	}
	if !ctx.Bot.MessageContentEnabled() {
		// The capture flow reads the draft content from the gateway; without
		// the intent it would capture an empty message.
		return ctx.Respond(announceErrorEmbed("Announcements need the message content intent. Ask an administrator to enable it."))
	}
	settings := announceGuildFor(m.core, ctx.GuildID)
	if !settings.Enabled {
		return ctx.Respond(announceErrorEmbed("Announcements are off on this server."))
	}

	target := ""
	if len(ctx.Args) > 0 {
		target = strings.TrimSpace(ctx.Args[0])
	}
	if target == "" {
		return ctx.Respond(announceErrorEmbed("Pick a text channel or thread."))
	}
	if _, err := snowflake.Parse(target); err != nil {
		return ctx.Respond(announceErrorEmbed("Pick a text channel or thread."))
	}
	ch := ctx.Bot.GetCachedChannel(target)
	if ch == nil || !sayChannelTypeOK(ch.Type()) {
		return ctx.Respond(announceErrorEmbed("Pick a text channel or thread."))
	}

	// The guild object is only the footer name; permission math runs through
	// the bot adapter's caches (GetUserPermissions, GetCachedRole).
	guildName := ""
	if guild := ctx.Bot.GetCachedGuild(ctx.GuildID); guild != nil {
		guildName = guild.Name
	}
	member := m.getMember(parseIDOrZero(ctx.GuildID), ctx.Author.ID)
	userPerms := m.userChannelPerms(ctx.Author.ID.String(), member, ch)
	botPerms := m.botChannelPerms(ch)
	gate := canAnnounce(settings, ctx.Author.ID.String(), memberRoleIDStrings(member), userPerms, botPerms)
	if gate != gateOK {
		return ctx.Respond(announceErrorEmbed(announceError(gate, target)))
	}

	// Arm-time capability snapshot for the confirm-embed warning (plan
	// section 2.1). Send re-reads it fresh; drift is acceptable.
	armCanPing := ctx.Bot.GetUserPermissions(ctx.Author.ID.String(), ctx.GuildID).Has(discord.PermissionMentionEveryone)

	now := time.Now().UTC()
	d := &draft{
		guildID:    ctx.GuildID,
		guildName:  guildName,
		channelID:  ctx.ChannelID,
		authorID:   ctx.Author.ID.String(),
		authorName: ctx.Author.EffectiveName(),
		targetID:   target,
		state:      draftArmed,
		armCanPing: armCanPing,
		createdAt:  now,
		expiresAt:  now.Add(settings.TTL),
	}
	m.putDraft(d)

	msg, err := ctx.RespondMessage(discord.MessageCreate{
		Embeds:     []discord.Embed{armedEmbed(d)},
		Components: cancelRow(),
	})
	if err != nil {
		m.deleteDraft(ctx.GuildID, ctx.ChannelID, d.authorID)
		return ctx.Respond(announceErrorEmbed("I couldn't start the announcement."))
	}
	m.setLifecycle(ctx.GuildID, ctx.ChannelID, d.authorID, msg.ID)
	return nil
}

// getMember resolves a member from cache with a REST fallback (the
// moderation getMember pattern, plan section 2.1). Nil means the member is
// unreachable; callers degrade to base-permission math.
func (m *AnnounceModule) getMember(guildID, userID snowflake.ID) *discord.Member {
	if mem := m.ctx.Bot.GetCachedMember(guildID.String(), userID.String()); mem != nil {
		return mem
	}
	if m.ctx.Rest != nil {
		if mem, err := m.ctx.Rest.GetMember(guildID, userID); err == nil && mem != nil {
			return mem
		}
	}
	return nil
}

// memberRoleIDStrings flattens a member's role IDs for the allowlist match.
func memberRoleIDStrings(member *discord.Member) []string {
	if member == nil {
		return nil
	}
	out := make([]string, 0, len(member.RoleIDs))
	for _, r := range member.RoleIDs {
		out = append(out, r.String())
	}
	return out
}

// userChannelPerms computes the invoker's effective permissions in the
// target channel (plan section 2.1 gate 3): the bot adapter's cache-computed
// guild-level permissions, then the channel overwrites. Threads carry no
// overwrites of their own; the parent channel's apply (plan section 12).
// A 0 result means "member not resolvable" and fails the gate with the
// standard error.
func (m *AnnounceModule) userChannelPerms(userID string, member *discord.Member, ch discord.GuildChannel) discord.Permissions {
	entries := m.channelOverwriteEntries(ch)
	guildPerms := m.ctx.Bot.GetUserPermissions(userID, guildIDOfChannel(ch))
	var roleIDs []snowflake.ID
	var memberID snowflake.ID
	if member != nil {
		roleIDs = member.RoleIDs
		memberID = member.User.ID
	}
	return guildPermsToChannel(guildPerms, entries, roleIDs, memberID, parseIDOrZero(guildIDOfChannel(ch)))
}

// botChannelPerms computes the bot's effective permissions in the target
// channel (plan section 2.1 gate 4), same overwrite math on the bot's own
// cached guild-level permissions.
func (m *AnnounceModule) botChannelPerms(ch discord.GuildChannel) discord.Permissions {
	entries := m.channelOverwriteEntries(ch)
	botID := parseIDOrZero(m.ctx.Bot.GetSelfUserID())
	guildPerms := m.ctx.Bot.GetUserPermissions(m.ctx.Bot.GetSelfUserID(), guildIDOfChannel(ch))
	var roleIDs []snowflake.ID
	if botMember := m.getMember(parseIDOrZero(guildIDOfChannel(ch)), botID); botMember != nil {
		roleIDs = botMember.RoleIDs
	}
	return guildPermsToChannel(guildPerms, entries, roleIDs, botID, parseIDOrZero(guildIDOfChannel(ch)))
}

// channelOverwriteEntries normalizes a channel's overwrites for the resolver.
// Role positions come from the role cache (only the roles the overwrites
// reference are fetched; uncached roles sort first, which is conservative:
// their overwrites apply before every cached role).
func (m *AnnounceModule) channelOverwriteEntries(ch discord.GuildChannel) []overwriteEntry {
	ows := ch.PermissionOverwrites()
	if len(ows) == 0 && ch.ParentID() != nil {
		if parent := m.ctx.Bot.GetCachedChannel(ch.ParentID().String()); parent != nil {
			ows = parent.PermissionOverwrites()
		}
	}
	guildID := parseIDOrZero(guildIDOfChannel(ch))
	var roles []rolePerms
	for _, ow := range ows {
		var id snowflake.ID
		switch o := ow.(type) {
		case discord.RolePermissionOverwrite:
			id = o.RoleID
		case *discord.RolePermissionOverwrite:
			if o != nil {
				id = o.RoleID
			}
		}
		if id == 0 || id == guildID {
			continue // @everyone entry needs no position
		}
		if r := m.ctx.Bot.GetCachedRole(guildID.String(), id.String()); r != nil {
			roles = append(roles, rolePerms{id: r.ID, position: r.Position})
		}
	}
	return overwritesFrom(ows, roles, guildID)
}

// parseIDOrZero parses a snowflake string leniently (0 on failure) for cache
// lookups, mirroring the dispatcher's safeParseID.
func parseIDOrZero(s string) snowflake.ID {
	id, err := snowflake.Parse(s)
	if err != nil {
		return 0
	}
	return id
}

// guildIDOfChannel reads the guild a channel belongs to; threads report the
// parent's guild through the same accessor.
func guildIDOfChannel(ch discord.GuildChannel) string {
	if ch == nil {
		return ""
	}
	return ch.GuildID().String()
}
