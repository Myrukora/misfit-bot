package announce

import (
	"slices"
	"sort"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// ── Allowlist ─────────────────────────────────────────────────────────────
//
// The allowlist gates /announce only (/say stays at the ManageMessages
// gate). Empty lists mean NO restriction, never deny-all: a guild that
// never configured anything is open to everyone who can manage messages.

// allowlistMatch reports whether the invoker passes the per-guild allowlist.
// A non-empty list requires a match: user ID in allow_users OR any role ID in
// allow_roles. Both lists empty means no restriction.
func allowlistMatch(allowUsers, allowRoles []string, userID string, roleIDs []string) bool {
	if len(allowUsers) == 0 && len(allowRoles) == 0 {
		return true
	}
	if slices.Contains(allowUsers, userID) {
		return true
	}
	for _, r := range roleIDs {
		if slices.Contains(allowRoles, r) {
			return true
		}
	}
	return false
}

// ── Channel permission resolver ───────────────────────────────────────────
//
// Discord computes no "can this user post in channel X" answer for arbitrary
// channels, so the resolver recomputes it from the guild base perms, the
// member's roles and the channel overwrites. It is pure on purpose: every
// input is a plain struct, which keeps the whole permission model
// table-testable without Discord.

// rolePerms is the resolver's view of one guild role.
type rolePerms struct {
	id       snowflake.ID
	position int
	perms    discord.Permissions
}

// Overwrite kinds, in application order: @everyone first, then roles by
// ascending position, then the member last.
const (
	owEveryone = iota
	owRole
	owMember
)

// overwriteEntry is one normalized channel permission overwrite.
type overwriteEntry struct {
	id    snowflake.ID
	allow discord.Permissions
	deny  discord.Permissions
	kind  int
	pos   int // role position; ordering only
}

// effectiveChannelPerms computes a member's effective permissions in one
// channel following Discord's model: start from the guild @everyone base, OR
// in every role the member holds, then apply overwrites in order
// (@everyone, roles by ascending position, member last). ADMINISTRATOR in
// the guild-level result bypasses overwrites entirely.
func effectiveChannelPerms(base discord.Permissions, roles []rolePerms, memberRoleIDs []snowflake.ID, overwrites []overwriteEntry, memberID, guildID snowflake.ID) discord.Permissions {
	perms := base
	byID := make(map[snowflake.ID]rolePerms, len(roles))
	for _, r := range roles {
		byID[r.id] = r
	}
	for _, id := range memberRoleIDs {
		if r, ok := byID[id]; ok {
			perms |= r.perms
		}
	}
	return guildPermsToChannel(perms, overwrites, memberRoleIDs, memberID, guildID)
}

// guildPermsToChannel applies channel overwrites to a member's ALREADY
// COMPUTED guild-level effective permissions: overwrite order is @everyone,
// then roles by ascending position, then the member last, each as
// (perms &^ deny) | allow. ADMINISTRATOR bypasses overwrites entirely.
//
// This is the seam the command layer uses: the bot adapter's
// GetUserPermissions already returns the member's guild-level permissions
// (cache-computed, Discord's model), so only the overwrite step is redone
// here.
func guildPermsToChannel(perms discord.Permissions, overwrites []overwriteEntry, memberRoleIDs []snowflake.ID, memberID, guildID snowflake.ID) discord.Permissions {
	if perms.Has(discord.PermissionAdministrator) {
		return ^discord.Permissions(0)
	}
	ordered := make([]overwriteEntry, len(overwrites))
	copy(ordered, overwrites)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].kind != ordered[j].kind {
			return ordered[i].kind < ordered[j].kind
		}
		return ordered[i].pos < ordered[j].pos
	})
	for _, ow := range ordered {
		applies := false
		switch ow.kind {
		case owEveryone:
			applies = ow.id == guildID
		case owRole:
			applies = slices.Contains(memberRoleIDs, ow.id)
		case owMember:
			applies = ow.id == memberID
		}
		if applies {
			perms = (perms &^ ow.deny) | ow.allow
		}
	}
	return perms
}

// rolePermsFrom converts cached guild roles for the resolver.
func rolePermsFrom(roles []discord.Role) []rolePerms {
	out := make([]rolePerms, 0, len(roles))
	for _, r := range roles {
		out = append(out, rolePerms{id: r.ID, position: r.Position, perms: r.Permissions})
	}
	return out
}

// overwritesFrom normalizes a channel's overwrites for the resolver: a role
// overwrite on the guild ID is the @everyone entry; role entries keep their
// position so higher roles apply later.
func overwritesFrom(ows discord.PermissionOverwrites, roles []rolePerms, guildID snowflake.ID) []overwriteEntry {
	posOf := make(map[snowflake.ID]int, len(roles))
	for _, r := range roles {
		posOf[r.id] = r.position
	}
	var out []overwriteEntry
	for _, ow := range ows {
		switch o := ow.(type) {
		case discord.RolePermissionOverwrite:
			if o.RoleID == guildID {
				out = append(out, overwriteEntry{id: o.RoleID, allow: o.Allow, deny: o.Deny, kind: owEveryone})
				continue
			}
			out = append(out, overwriteEntry{id: o.RoleID, allow: o.Allow, deny: o.Deny, kind: owRole, pos: posOf[o.RoleID]})
		case *discord.RolePermissionOverwrite:
			if o == nil {
				continue
			}
			if o.RoleID == guildID {
				out = append(out, overwriteEntry{id: o.RoleID, allow: o.Allow, deny: o.Deny, kind: owEveryone})
				continue
			}
			out = append(out, overwriteEntry{id: o.RoleID, allow: o.Allow, deny: o.Deny, kind: owRole, pos: posOf[o.RoleID]})
		case discord.MemberPermissionOverwrite:
			out = append(out, overwriteEntry{id: o.UserID, allow: o.Allow, deny: o.Deny, kind: owMember})
		case *discord.MemberPermissionOverwrite:
			if o == nil {
				continue
			}
			out = append(out, overwriteEntry{id: o.UserID, allow: o.Allow, deny: o.Deny, kind: owMember})
		}
	}
	return out
}

// ── Gate checks ───────────────────────────────────────────────────────────

// canPostIn reports whether perms allow posting a plain message in a channel.
func canPostIn(perms discord.Permissions) bool {
	return perms.Has(discord.PermissionViewChannel, discord.PermissionSendMessages)
}

// botCanPostIn reports whether perms let the bot deliver an announcement in
// the target channel (post, embed, files).
func botCanPostIn(perms discord.Permissions) bool {
	return perms.Has(discord.PermissionViewChannel, discord.PermissionSendMessages,
		discord.PermissionEmbedLinks, discord.PermissionAttachFiles)
}

// invokerCanMentionEveryone is the user-level half of the @everyone gate:
// the "Mention @everyone, @here, and All Roles" permission bit. The server-
// level half is the guild's allow_everyone setting.
func invokerCanMentionEveryone(perms discord.Permissions) bool {
	return perms.Has(discord.PermissionMentionEveryone)
}

// announceGate is why /announce was refused, mapped 1:1 to the ephemeral
// error copy. Gate 1 (ManageMessages) is the dispatcher's RequiredPerm and
// never reaches this enum.
type announceGate int

const (
	gateOK announceGate = iota
	gateAllowlist
	gateTargetSend
	gateBotTarget
)

// canAnnounce composes gates 2-4 of the /announce permission model. Every
// perms argument is pre-resolved (the command layer fetches cache/REST data),
// which keeps the composition pure and testable.
func canAnnounce(g guildSettings, userID string, roleIDs []string, userTargetPerms, botTargetPerms discord.Permissions) announceGate {
	if !allowlistMatch(g.AllowUsers, g.AllowRoles, userID, roleIDs) {
		return gateAllowlist
	}
	if !canPostIn(userTargetPerms) {
		return gateTargetSend
	}
	if !botCanPostIn(botTargetPerms) {
		return gateBotTarget
	}
	return gateOK
}

// announceError renders the user-facing message for a refused gate. The
// target renders as a channel mention so the error points at the exact
// channel.
func announceError(gate announceGate, target string) string {
	switch gate {
	case gateAllowlist:
		return "You are not allowed to use /announce here."
	case gateTargetSend:
		return "You can't send messages in <#" + target + ">."
	case gateBotTarget:
		return "I can't post in <#" + target + ">."
	default:
		return ""
	}
}
