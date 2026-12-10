package announce

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

const (
	tGuild  = snowflake.ID(100)
	tUser   = snowflake.ID(1)
	tRoleA  = snowflake.ID(10)
	tRoleB  = snowflake.ID(11)
	tRoleHi = snowflake.ID(12)
)

func TestAllowlistMatch(t *testing.T) {
	cases := []struct {
		name         string
		users, roles []string
		userID       string
		roleIDs      []string
		want         bool
	}{
		{"both empty is no restriction", nil, nil, "1", nil, true},
		{"both empty even with invoker roles", nil, nil, "1", []string{"10"}, true},
		{"user in list", []string{"1", "2"}, nil, "1", nil, true},
		{"user miss, no roles", []string{"2"}, nil, "1", nil, false},
		{"role in list", nil, []string{"10"}, "1", []string{"10"}, true},
		{"role miss", nil, []string{"11"}, "1", []string{"10"}, false},
		{"user miss but role hits", []string{"9"}, []string{"10"}, "1", []string{"9", "10"}, true},
		{"both miss", []string{"9"}, []string{"8"}, "1", []string{"7"}, false},
		{"users configured, invoker roles miss the empty role list", []string{"9"}, nil, "1", []string{"10"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := allowlistMatch(tc.users, tc.roles, tc.userID, tc.roleIDs); got != tc.want {
				t.Errorf("allowlistMatch(users=%v, roles=%v, user=%q, roleIDs=%v) = %v, want %v",
					tc.users, tc.roles, tc.userID, tc.roleIDs, got, tc.want)
			}
		})
	}
}

func TestEffectiveChannelPerms(t *testing.T) {
	view := discord.PermissionViewChannel
	send := discord.PermissionSendMessages

	baseRoles := []rolePerms{
		{id: tRoleA, position: 1, perms: send},
		{id: tRoleB, position: 2, perms: 0},
		{id: tRoleHi, position: 3, perms: 0},
	}
	holdsA := []snowflake.ID{tRoleA}

	cases := []struct {
		name       string
		base       discord.Permissions
		roles      []rolePerms
		memberRole []snowflake.ID
		ows        []overwriteEntry
		member     snowflake.ID
		want       discord.Permissions
	}{
		{"guild base alone, no overwrites", view, baseRoles, nil, nil, tUser, view},
		{"held role grants post", view, baseRoles, holdsA, nil, tUser, view | send},
		{"unheld role grants nothing", view, baseRoles, []snowflake.ID{tRoleB}, nil, tUser, view},
		{"everyone overwrite denies a granted send", view | send, baseRoles, nil,
			[]overwriteEntry{{id: tGuild, deny: send, kind: owEveryone}}, tUser, view},
		{"everyone overwrite allows a base deny", view, baseRoles, nil,
			[]overwriteEntry{{id: tGuild, allow: send, kind: owEveryone}}, tUser, view | send},
		{"role overwrite denies a role-granted send", view, baseRoles, holdsA,
			[]overwriteEntry{{id: tRoleA, deny: send, kind: owRole, pos: 1}}, tUser, view},
		{"member overwrite beats a role allow", view, baseRoles, holdsA,
			[]overwriteEntry{
				{id: tRoleA, allow: send, kind: owRole, pos: 1},
				{id: tUser, deny: send, kind: owMember},
			}, tUser, view},
		{"member overwrite beats an everyone deny", view, baseRoles, nil,
			[]overwriteEntry{
				{id: tGuild, deny: send, kind: owEveryone},
				{id: tUser, allow: send, kind: owMember},
			}, tUser, view | send},
		{"higher role position applies later and wins", view, baseRoles, []snowflake.ID{tRoleA, tRoleHi},
			[]overwriteEntry{
				{id: tRoleA, allow: send, kind: owRole, pos: 1},
				{id: tRoleHi, deny: send, kind: owRole, pos: 3},
			}, tUser, view},
		{"lower role position loses to a higher one", view, baseRoles, []snowflake.ID{tRoleA, tRoleHi},
			[]overwriteEntry{
				{id: tRoleHi, allow: send, kind: owRole, pos: 3},
				{id: tRoleA, deny: send, kind: owRole, pos: 1},
			}, tUser, view | send},
		{"overwrite for an unheld role is ignored", view, baseRoles, holdsA,
			[]overwriteEntry{{id: tRoleB, deny: send, kind: owRole, pos: 2}}, tUser, view | send},
		{"overwrite for another member is ignored", view, baseRoles, holdsA,
			[]overwriteEntry{{id: snowflake.ID(77), deny: send, kind: owMember}}, tUser, view | send},
		{"admin bypasses channel overwrites", view | discord.PermissionAdministrator, baseRoles, nil,
			[]overwriteEntry{{id: tGuild, deny: view, kind: owEveryone}}, tUser, ^discord.Permissions(0)},
		{"thread shape: nil overwrites fall back to guild level", view, baseRoles, holdsA, nil, tUser, view | send},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := effectiveChannelPerms(tc.base, tc.roles, tc.memberRole, tc.ows, tc.member, tGuild)
			if got != tc.want {
				t.Errorf("effectiveChannelPerms = %b, want %b", got, tc.want)
			}
		})
	}
}

func TestOverwritesFrom(t *testing.T) {
	ows := discord.PermissionOverwrites{
		discord.RolePermissionOverwrite{RoleID: tGuild, Deny: discord.PermissionViewChannel},
		discord.RolePermissionOverwrite{RoleID: tRoleA, Allow: discord.PermissionSendMessages},
		discord.MemberPermissionOverwrite{UserID: tUser, Deny: discord.PermissionSendMessages},
	}
	got := overwritesFrom(ows, rolePermsFrom([]discord.Role{
		{ID: tRoleA, Position: 4},
	}), tGuild)
	if len(got) != 3 {
		t.Fatalf("entries = %d, want 3", len(got))
	}
	var everyone, role, member overwriteEntry
	for _, e := range got {
		switch e.kind {
		case owEveryone:
			everyone = e
		case owRole:
			role = e
		case owMember:
			member = e
		}
	}
	if everyone.id != tGuild || everyone.deny != discord.PermissionViewChannel {
		t.Errorf("everyone entry = %+v, want guild id denying view", everyone)
	}
	if role.id != tRoleA || role.pos != 4 || role.allow != discord.PermissionSendMessages {
		t.Errorf("role entry = %+v, want tRoleA at position 4 allowing send", role)
	}
	if member.id != tUser || member.deny != discord.PermissionSendMessages {
		t.Errorf("member entry = %+v, want tUser denying send", member)
	}
}

func TestGateChecks(t *testing.T) {
	view := discord.PermissionViewChannel
	send := discord.PermissionSendMessages
	embed := discord.PermissionEmbedLinks
	attach := discord.PermissionAttachFiles

	if !canPostIn(view | send) {
		t.Error("canPostIn(view|send) = false, want true")
	}
	if canPostIn(view) {
		t.Error("canPostIn(view) = true, want false (no send)")
	}
	if !botCanPostIn(view | send | embed | attach) {
		t.Error("botCanPostIn(full) = false, want true")
	}
	if botCanPostIn(view | send | embed) {
		t.Error("botCanPostIn without attach = true, want false")
	}
	if !invokerCanMentionEveryone(discord.PermissionMentionEveryone | view) {
		t.Error("capability bit not detected")
	}
	if invokerCanMentionEveryone(view | send) {
		t.Error("capability bit detected without the bit")
	}
}

func TestCanAnnounce(t *testing.T) {
	view := discord.PermissionViewChannel
	send := discord.PermissionSendMessages
	embed := discord.PermissionEmbedLinks
	attach := discord.PermissionAttachFiles
	full := view | send | embed | attach
	open := guildSettings{Enabled: true, TTL: defaultTTL}

	if got := canAnnounce(open, "1", nil, view|send, full); got != gateOK {
		t.Errorf("open allowlist = %v, want gateOK", got)
	}
	strict := guildSettings{Enabled: true, TTL: defaultTTL, AllowUsers: []string{"2"}, AllowRoles: []string{"10"}}
	if got := canAnnounce(strict, "1", []string{"10"}, view|send, full); got != gateOK {
		t.Errorf("role match = %v, want gateOK", got)
	}
	if got := canAnnounce(strict, "1", []string{"11"}, view|send, full); got != gateAllowlist {
		t.Errorf("allowlist miss = %v, want gateAllowlist", got)
	}
	if got := canAnnounce(open, "1", nil, view, full); got != gateTargetSend {
		t.Errorf("target send miss = %v, want gateTargetSend", got)
	}
	if got := canAnnounce(open, "1", nil, view|send, view|send); got != gateBotTarget {
		t.Errorf("bot post miss = %v, want gateBotTarget", got)
	}
	// Gate order: the allowlist is checked before channel perms.
	if got := canAnnounce(strict, "1", nil, view, view|send); got != gateAllowlist {
		t.Errorf("allowlist miss with bad target = %v, want gateAllowlist (order)", got)
	}
}

func TestAnnounceError(t *testing.T) {
	cases := []struct {
		gate announceGate
		want string
	}{
		{gateAllowlist, "You are not allowed to use /announce here."},
		{gateTargetSend, "You can't send messages in <#555>."},
		{gateBotTarget, "I can't post in <#555>."},
		{gateOK, ""},
	}
	for _, tc := range cases {
		if got := announceError(tc.gate, "555"); got != tc.want {
			t.Errorf("announceError(%v) = %q, want %q", tc.gate, got, tc.want)
		}
	}
}
