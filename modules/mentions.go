package modules

import "regexp"

// MentionLookup resolves the three Discord mention targets to display names.
// A false return means "unknown": callers leave the raw token in place rather
// than inventing a name.
type MentionLookup interface {
	UserName(userID string) (string, bool)
	RoleName(guildID, roleID string) (string, bool)
	ChannelName(channelID string) (string, bool)
}

// mentionToken matches the four mention forms Discord accepts in message
// bodies: <@id>, <@!id>, <@&roleID> and <#channelID>. @everyone and @here
// are words, not tokens, and stay untouched.
var mentionToken = regexp.MustCompile(`<(?:@!?(\d+)|@&(\d+)|#(\d+))>`)

// ResolveMentions replaces every mention token in body with its display
// name: @Name for users and roles, #name for channels. Tokens the lookup
// cannot resolve are left exactly as they are, so a cold cache degrades to
// the raw syntax instead of losing information.
func ResolveMentions(body, guildID string, lookup MentionLookup) string {
	if body == "" || lookup == nil {
		return body
	}
	return mentionToken.ReplaceAllStringFunc(body, func(tok string) string {
		m := mentionToken.FindStringSubmatch(tok)
		switch {
		case m[1] != "":
			if name, ok := lookup.UserName(m[1]); ok && name != "" {
				return "@" + name
			}
		case m[2] != "":
			if name, ok := lookup.RoleName(guildID, m[2]); ok && name != "" {
				return "@" + name
			}
		case m[3] != "":
			if name, ok := lookup.ChannelName(m[3]); ok && name != "" {
				return "#" + name
			}
		}
		return tok
	})
}
