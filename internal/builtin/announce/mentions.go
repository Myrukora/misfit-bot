package announce

import (
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// maxMentionLookups caps the REST round trips a single record pays for
// mention resolution. Past the cap the remaining tokens stay raw and the
// dashboard fills them in from cache when the history is viewed.
const maxMentionLookups = 12

// restMentionResolver resolves mention targets through the REST API. The
// module context carries no cache, so the send-time freeze pays one lookup
// per distinct target and memoizes the result for the record.
type restMentionResolver struct {
	rest    rest.Rest
	guildID string
	memo    map[string]string
	misses  map[string]bool
	lookups int
}

func newRestMentionResolver(r rest.Rest, guildID string) *restMentionResolver {
	return &restMentionResolver{
		rest:    r,
		guildID: guildID,
		memo:    map[string]string{},
		misses:  map[string]bool{},
	}
}

func (r *restMentionResolver) lookup(key string, fn func() string) (string, bool) {
	if name, ok := r.memo[key]; ok {
		return name, name != ""
	}
	if r.misses[key] || r.lookups >= maxMentionLookups {
		return "", false
	}
	r.lookups++
	name := fn()
	if name == "" {
		r.misses[key] = true
		return "", false
	}
	r.memo[key] = name
	return name, true
}

func (r *restMentionResolver) UserName(userID string) (string, bool) {
	return r.lookup("u"+userID, func() string {
		gid, err1 := snowflake.Parse(r.guildID)
		uid, err2 := snowflake.Parse(userID)
		if err1 != nil || err2 != nil {
			return ""
		}
		mem, err := r.rest.GetMember(gid, uid)
		if err != nil || mem == nil {
			return ""
		}
		if mem.Nick != nil && *mem.Nick != "" {
			return *mem.Nick
		}
		return mem.User.EffectiveName()
	})
}

func (r *restMentionResolver) RoleName(_, roleID string) (string, bool) {
	return r.lookup("r"+roleID, func() string {
		gid, err1 := snowflake.Parse(r.guildID)
		rid, err2 := snowflake.Parse(roleID)
		if err1 != nil || err2 != nil {
			return ""
		}
		role, err := r.rest.GetRole(gid, rid)
		if err != nil || role == nil {
			return ""
		}
		return role.Name
	})
}

func (r *restMentionResolver) ChannelName(channelID string) (string, bool) {
	return r.lookup("c"+channelID, func() string {
		cid, err := snowflake.Parse(channelID)
		if err != nil {
			return ""
		}
		ch, err := r.rest.GetChannel(cid)
		if err != nil || ch == nil {
			return ""
		}
		return ch.Name()
	})
}
