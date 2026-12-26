package dashboard

import (
	"mime"
	"net/http"
	"time"

	"github.com/misfit/bot/modules"
)

// ── /api/guilds/<gid>/recorder... ─────────────────────────────────────────
//
// The recorder builtin's dashboard surface. The dispatcher (routeAPI, api2.go)
// runs guildAPIGuard before handing off here, but this handler re-checks the
// guild id and management rights anyway — defence in depth, matching the
// announce/imagefilter endpoints. No request-supplied string reaches the
// filesystem: the recording id is validated inside the module's store before it
// is joined into a path.

// recorderAdmin resolves the recorder builtin's dashboard surface.
func (m *DashboardModule) recorderAdmin() (modules.RecorderAdmin, bool) {
	if m.bot == nil {
		return nil, false
	}
	getter, ok := m.bot.GetModuleManager().(interface {
		Get(string) (modules.Module, bool)
	})
	if !ok {
		return nil, false
	}
	mod, ok := getter.Get("recorder")
	if !ok {
		return nil, false
	}
	adm, ok := mod.(modules.RecorderAdmin)
	return adm, ok
}

// recorderPageData is the per-server Recordings tab payload. Rows are fetched
// client-side from the guild-guarded endpoint, so the page ships only the guild
// id.
type recorderPageData struct {
	Guild string
}

// renderGuildRecorder renders the Recordings tab: the archive list with a
// download and a delete per row. Settings live on the Modules page, rendered
// automatically from the module's WebConfigurable schema.
func (m *DashboardModule) renderGuildRecorder(w http.ResponseWriter, r *http.Request, us *userSession, guildID string) {
	if us == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if !m.canManageGuild(us, guildID) {
		http.Redirect(w, r, "/g/"+guildID+"/commands", http.StatusSeeOther)
		return
	}
	d := m.baseData(us)
	d.Page = "grecorder"
	d.GuildID = guildID
	d.GuildName = m.guildDisplayName(guildID, us)
	d.Content = recorderPageData{Guild: guildID}
	m.tmpl.render(w, "rd_recorder", d)
}

// validRecordingID accepts only the character set a recording id can contain:
// a UTC timestamp, an optional numeric collision suffix, all separated by
// dashes. Anything else (dots, slashes, encoded separators) is refused.
func validRecordingID(id string) bool {
	if len(id) == 0 || len(id) > 40 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '-':
		default:
			return false
		}
	}
	return true
}

// subPathAfter returns the path segments following the first occurrence of name.
func subPathAfter(parts []string, name string) []string {
	for i, p := range parts {
		if p == name {
			return parts[i+1:]
		}
	}
	return nil
}

// routeRecorderAPI dispatches /api/guilds/<gid>/recorder[/<id>[/download]].
func (m *DashboardModule) routeRecorderAPI(w http.ResponseWriter, r *http.Request, meth string, parts []string) {
	us := sessionOf(r)
	if us == nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	gid := parts[1]
	if !validGuildID(gid) {
		writeError(w, http.StatusBadRequest, "invalid guild id")
		return
	}
	adm, ok := m.recorderAdmin()
	if !ok {
		writeError(w, http.StatusNotFound, "recorder module not loaded")
		return
	}
	if !m.canManageGuild(us, gid) {
		writeError(w, http.StatusForbidden, "insufficient permissions")
		return
	}

	// parts: [api guilds <gid> recorder ...] — everything after the literal
	// "recorder" segment. Finding the segment rather than hardcoding an index
	// keeps this correct if the route ever gains a prefix.
	rest := subPathAfter(parts, "recorder")
	var id, action string
	if len(rest) >= 1 {
		id = rest[0]
	}
	if len(rest) >= 2 {
		action = rest[1]
	}
	// Reject an id that cannot possibly be a recording id BEFORE handing it to
	// the module. The module validates its own ids too, but a ".", ".." or any
	// segment with a separator or percent-decode artifact has no business
	// travelling any further than this line.
	if id != "" && !validRecordingID(id) {
		writeError(w, http.StatusNotFound, "recording not found")
		return
	}

	switch {
	case meth == "GET" && id == "":
		recs := adm.RecorderList(gid)
		writeJSON(w, http.StatusOK, map[string]any{"recordings": recs})

	case meth == "GET" && id != "" && action == "download":
		rc, _, err := adm.RecorderOpen(gid, id)
		if err != nil {
			writeError(w, http.StatusNotFound, "recording not found")
			return
		}
		defer rc.Close()
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
			"filename": id + ".zip",
		}))
		// ServeContent gives range support and correct Content-Length.
		http.ServeContent(w, r, id+".zip", time.Time{}, rc)

	case meth == "DELETE" && id != "":
		if err := adm.RecorderDelete(gid, id); err != nil {
			writeError(w, http.StatusNotFound, "recording not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": id})

	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}
