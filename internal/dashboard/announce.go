package dashboard

import (
	"net/http"

	"github.com/misfit/bot/modules"
)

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
		writeJSON(w, http.StatusOK, map[string]any{"records": adm.AnnounceHistory(gid)})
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
