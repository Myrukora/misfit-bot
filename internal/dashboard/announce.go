package dashboard

import (
	"net/http"

	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/modules"
)

// announceRecordView adds best-effort display names to a history record.
// The embedded record's JSON keys are unchanged; the UI falls back to the
// raw ids whenever a name is missing from cache.
type announceRecordView struct {
	modules.AnnounceRecord
	FromName string `json:"from_name,omitempty"`
	ToName   string `json:"to_name,omitempty"`
}

// channelDisplayName resolves a channel id to "#name" from the cache,
// best effort: a nil client or a cache miss yields "" and the UI shows the
// id instead. Same guard shape as the guild-scope checker.
func (m *DashboardModule) channelDisplayName(channelID string) string {
	cid, err := snowflake.Parse(channelID)
	if err != nil || cid == 0 || m.client == nil || m.client.Caches == nil {
		return ""
	}
	if ch, ok := m.client.Caches.Channel(cid); ok {
		return "#" + ch.Name()
	}
	return ""
}

// cacheMentionResolver resolves mention targets from the live caches, one
// instance per guild. A miss leaves the token raw: the UI then shows the raw
// syntax, degrading visibly instead of inventing a name.
type cacheMentionResolver struct {
	m       *DashboardModule
	guildID string
}

func (r cacheMentionResolver) UserName(userID string) (string, bool) {
	uid, ok := parseSnowflake(userID)
	if !ok {
		return "", false
	}
	gid, ok := parseSnowflake(r.guildID)
	if !ok || r.m.client == nil || r.m.client.Caches == nil {
		return "", false
	}
	mem, ok := r.m.client.Caches.Member(gid, uid)
	if !ok {
		return "", false
	}
	if mem.Nick != nil && *mem.Nick != "" {
		return *mem.Nick, true
	}
	return mem.User.EffectiveName(), true
}

func (r cacheMentionResolver) RoleName(_, roleID string) (string, bool) {
	rid, ok := parseSnowflake(roleID)
	if !ok {
		return "", false
	}
	gid, ok := parseSnowflake(r.guildID)
	if !ok || r.m.client == nil || r.m.client.Caches == nil {
		return "", false
	}
	role, ok := r.m.client.Caches.Role(gid, rid)
	if !ok {
		return "", false
	}
	return role.Name, true
}

func (r cacheMentionResolver) ChannelName(channelID string) (string, bool) {
	cid, ok := parseSnowflake(channelID)
	if !ok || r.m.client == nil || r.m.client.Caches == nil {
		return "", false
	}
	ch, ok := r.m.client.Caches.Channel(cid)
	if !ok {
		return "", false
	}
	return ch.Name(), true
}

func parseSnowflake(id string) (snowflake.ID, bool) {
	parsed, err := snowflake.Parse(id)
	if err != nil || parsed == 0 {
		return 0, false
	}
	return parsed, true
}

// ── /api/guilds/<gid>/announce/history ────────────────────────────────────
//
// Read-only history endpoint for the announce builtin's per-guild history
// tab. The dispatcher (routeAPI, api2.go) runs guildAPIGuard before the
// handoff, so session + manage rights + CSRF are already enforced; this
// handler re-checks the guild id and manage rights (defense in depth, same
// rule as the imagefilter guild endpoints) and never touches the store with
// an unvalidated id.

// announceAdmin resolves the announce builtin's dashboard surface.
func (m *DashboardModule) announceAdmin() (modules.AnnounceAdmin, bool) {
	if m.bot == nil {
		return nil, false
	}
	getter, ok := m.bot.GetModuleManager().(interface {
		Get(string) (modules.Module, bool)
	})
	if !ok {
		return nil, false
	}
	mod, ok := getter.Get("announce")
	if !ok {
		return nil, false
	}
	adm, ok := mod.(modules.AnnounceAdmin)
	return adm, ok
}

// routeAnnounceAPI dispatches the guild-scoped /api/guilds/<gid>/announce...
// subtree. Called from the guild dispatcher in api2.go; meth is the
// upper-cased request method, parts the path after /api.
func (m *DashboardModule) routeAnnounceAPI(w http.ResponseWriter, r *http.Request, meth string, parts []string) {
	us := sessionOf(r)
	if us == nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	gid := parts[1]
	// Validate the guild id BEFORE any store access: the module builds
	// <dataDir>/announce-history/<gid>.json from it, so ".", "..", "null"
	// (which Parse accepts as 0) or anything with a separator must be
	// refused here rather than reaching the module.
	if !validGuildID(gid) {
		writeError(w, http.StatusBadRequest, "invalid guild id")
		return
	}
	adm, ok := m.announceAdmin()
	if !ok {
		writeError(w, http.StatusNotFound, "announce module not loaded")
		return
	}
	// Staff+ managing THIS guild (same rule as guild-scoped module config).
	if !m.canManageGuild(us, gid) {
		writeError(w, http.StatusForbidden, "insufficient permissions")
		return
	}

	sub := ""
	if len(parts) >= 4 {
		sub = parts[3]
	}
	switch {
	case meth == "GET" && sub == "history":
		recs := adm.AnnounceHistory(gid)
		views := make([]announceRecordView, 0, len(recs))
		resolver := cacheMentionResolver{m: m, guildID: gid}
		for _, rec := range recs {
			v := announceRecordView{AnnounceRecord: rec}
			v.FromName = m.channelDisplayName(rec.ChannelID)
			v.ToName = m.channelDisplayName(rec.TargetID)
			// Prefer the segments frozen at send time; cache-resolve
			// whatever they could not (or pre-segment records never had).
			segs := rec.BodySegments
			if len(segs) == 0 {
				segs = modules.ParseBody(rec.Body)
			} else {
				// copy: the store cache owns the original slices
				segs = append([]modules.BodySegment(nil), segs...)
			}
			modules.ResolveSegments(segs, gid, resolver, true)
			v.BodySegments = segs
			views = append(views, v)
		}
		writeJSON(w, http.StatusOK, map[string]any{"records": views})
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

// announcePageData is the per-server Announce tab payload. The history rows
// themselves are fetched client-side (app.js) from the guild-guarded
// endpoint, so the page ships only the guild id.
type announcePageData struct {
	Guild string
}

// renderGuildAnnounce renders the per-server Announce tab: the read-only
// send history. Settings (enabled, allowlist, audit channel, draft lifetime)
// live on the Modules page, auto-rendered from the WebConfigurable schema.
func (m *DashboardModule) renderGuildAnnounce(w http.ResponseWriter, r *http.Request, us *userSession, guildID string) {
	if us == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if !m.canManageGuild(us, guildID) {
		http.Redirect(w, r, "/g/"+guildID+"/commands", http.StatusSeeOther)
		return
	}
	d := m.baseData(us)
	d.Page = "gannounce"
	d.GuildID = guildID
	d.GuildName = m.guildDisplayName(guildID, us)
	d.Content = announcePageData{Guild: guildID}
	m.tmpl.render(w, "rd_announce", d)
}
