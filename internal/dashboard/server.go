package dashboard

import (
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"
)

// buildHandler assembles the global middleware chain and route table.
// Order: panic-recovery → request-log → security-headers → auth(cookie) → router.
// Panic recovery is mandatory: the dashboard runs in-process with the gateway,
// so an unrecovered panic would crash the whole bot.
func (m *DashboardModule) buildHandler() http.Handler {
	mux := http.NewServeMux()
	staticHandler := http.FileServer(http.FS(staticSubFS()))
	mux.Handle("/static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Assets are embedded (no mtime/ETag), so a browser would otherwise
		// keep a stale copy across updates. Templates version the URLs
		// (?v=<bot version>); this header also forces revalidation.
		w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
		staticHandler.ServeHTTP(w, r)
	})))
	mux.HandleFunc("/", m.route)

	var h http.Handler = mux
	// audit sits inside authMiddleware so the session is already attached.
	h = m.auditMiddleware(h)
	h = m.authMiddleware(h)
	h = m.securityHeaders(h)
	h = m.logMiddleware(h)
	h = m.recoverMiddleware(h)
	return h
}

// recoverMiddleware turns handler panics into 500s — the dashboard runs in-process, so a panic must never escape.
func (m *DashboardModule) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				m.logger.Error("Dashboard panic recovered: %v\n%s", rec, debug.Stack())
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// logMiddleware logs one line per request with status and duration. The defer
// runs even when a handler panics, so a crashing request is still auditable
// (status is reported as 500 when the response never completed).
func (m *DashboardModule) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		completed := false
		defer func() {
			if !completed {
				sw.status = http.StatusInternalServerError
			}
			uid := ""
			if us := sessionOf(r); us != nil {
				uid = us.userID.String()
			}
			m.logger.Info("dashboard %s %s -> %d (%s) user=%s", r.Method, r.URL.Path, sw.status, time.Since(start), uid)
		}()
		next.ServeHTTP(sw, r)
		completed = true
	})
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	auditDetail string // optional handler-supplied detail, no content payloads
}

// WriteHeader records the status code before delegating to the wrapped writer.
func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Flush forwards flushes (SSE streams) to the wrapped writer; without this the
// wrapper would hide http.Flusher from the handler.
func (s *statusWriter) Flush() {
	if fl, ok := s.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// securityHeaders sets conservative security headers (CSP, nosniff, frame denial).
func (m *DashboardModule) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		// Dashboard pages are private, dynamic, and audited: no browser or
		// reverse-proxy cache should satisfy a visit without hitting the bot.
		// The static handler overrides this with its own revalidation header.
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https: data:; media-src 'self' https://cdn.discordapp.com https://media.discordapp.net; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; font-src https://fonts.gstatic.com; script-src 'self'; connect-src 'self'")
		next.ServeHTTP(w, r)
	})
}

// route dispatches all non-static requests. API lives under /api, pages at the
// root, OAuth flow at /login,/callback,/logout.
func (m *DashboardModule) route(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/" || path == "" {
		if r.Method == "GET" {
			m.requireAuthed(m.handleServersPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch parts[0] {
	case "login":
		if r.Method == "GET" {
			m.handleLoginPage(w, r)
		} else {
			m.handleLoginStart(w, r)
		}
		return
	case "tos", "policy":
		// Public: linked from the login card, so no session is required.
		if r.Method != "GET" {
			methodNotAllowed(w)
			return
		}
		doc := "terms"
		if parts[0] == "policy" {
			doc = "privacy"
		}
		m.handleLegalPage(w, r, doc)
		return
	case "logout":
		m.handleLogout(w, r)
		return
	case "callback":
		m.handleCallback(w, r)
		return
	case "overview":
		if r.Method == "GET" {
			m.requireOwner(m.handleIndex)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "config":
		// Super-owner only: bot-wide core configuration (redesign moved it
		// off the server picker to its own page).
		if r.Method == "GET" {
			m.requireOwner(m.handleConfigPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "admin":
		// Legacy: the admin panel moved to /config in the redesign.
		http.Redirect(w, r, "/config", http.StatusSeeOther)
		return
	case "g":
		// Server-scoped dashboard: /g/<id> (→ /g/<id>/commands), /g/<id>/commands,
		// /g/<id>/tickets, /g/<id>/modules, … Everything under this prefix is
		// scoped to ONE guild; core config and bot-wide pages are NOT reachable
		// here.
		if r.Method != "GET" {
			methodNotAllowed(w)
			return
		}
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		gid := parts[1]
		guarded := m.requireGuild(gid, func(w http.ResponseWriter, r *http.Request) {
			if len(parts) == 2 {
				// /g/<id> → the first per-server page (no dedicated home page).
				http.Redirect(w, r, "/g/"+gid+"/commands", http.StatusSeeOther)
				return
			}
			if parts[2] == "imagefilter" {
				m.handleGuildImageFilterPage(w, r, gid)
				return
			}
			m.handleGuildScopedPage(w, r, gid, parts[2])
		})
		guarded(w, r)
		return
	case "guild":
		// Legacy pre-redesign per-server page: superseded by /g/<id>/…,
		// kept only as a redirect so old links still land somewhere sensible.
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		if r.Method == "GET" {
			m.requireGuild(parts[1], func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/g/"+parts[1]+"/commands", http.StatusSeeOther)
			})(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "modules":
		if r.Method == "GET" {
			m.requireOwner(m.handleModulesPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "settings":
		// Task 11c: the Configuration tab is the new home for core config;
		// /settings redirects (module settings moved to per-module sections).
		if r.Method == "GET" {
			m.requireAuthed(func(w http.ResponseWriter, r *http.Request) {
				// Preserve the selected guild so old /settings?guild=<id>
				// links keep targeting the same server.
				target := "/configuration"
				if g := r.URL.Query().Get("guild"); g != "" {
					target += "?guild=" + url.QueryEscape(g)
				}
				http.Redirect(w, r, target, http.StatusSeeOther)
			})(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "configuration":
		// Superseded by /config (super owner) and per-server module pages;
		// kept as a redirect so old links still land somewhere sensible.
		if r.Method == "GET" {
			m.requireAuthed(func(w http.ResponseWriter, r *http.Request) {
				us := sessionOf(r)
				level := m.resolveLevel(us)
				switch {
				case level == lvlOwner:
					http.Redirect(w, r, "/config", http.StatusSeeOther)
				case len(r.URL.Query().Get("guild")) > 0 && m.canManageGuild(us, r.URL.Query().Get("guild")):
					http.Redirect(w, r, "/g/"+r.URL.Query().Get("guild")+"/modules", http.StatusSeeOther)
				default:
					http.Redirect(w, r, "/", http.StatusSeeOther)
				}
			})(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "tickets":
		if r.Method == "GET" {
			m.requireAuthed(m.handleTicketsPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "permissions":
		if r.Method == "GET" {
			m.requireOwner(m.handlePermissionsPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "logs":
		if r.Method == "GET" {
			m.requireOwner(m.handleLogsPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "audit":
		if r.Method == "GET" {
			m.requireOwner(m.handleAuditPage)(w, r)
			return
		}
		methodNotAllowed(w)
		return
	case "mcp":
		// MCP is bearer-token based: no session/CSRF needed. It inherits
		// panic-recovery/logging/security-headers middleware automatically
		// since route() is wrapped by them. The dashboard never imports the
		// MCP package — the handler is injected via Deps.
		if m.mcp != nil {
			m.mcp.ServeHTTP(w, r)
		} else {
			http.NotFound(w, r)
		}
		return
	case "api":
		m.routeAPI(w, r, parts[1:])
		return
	}
	http.NotFound(w, r)
}

// methodNotAllowed writes a plain 405 (page routes only accept GET).
func methodNotAllowed(w http.ResponseWriter) {
	http.Error(w, "405 method not allowed", http.StatusMethodNotAllowed)
}

// baseData builds the renderData shared by all pages (user, level, guilds, nav
// flags, CSRF). Pass the page-specific payload via Content separately.
func (m *DashboardModule) baseData(us *userSession) renderData {
	id := m.botIdentity()
	assetVersion := ""
	if m.bot != nil {
		assetVersion = m.bot.GetVersion()
	}
	d := renderData{Bot: id.Name, BotAvatar: id.Avatar, User: nil, Level: lvlRegular, Guilds: []guildOpt{}, CSRF: "", ShowSidebar: true, AssetVersion: assetVersion, Gated: m.gatedMode()}
	if us != nil {
		level := m.resolveLevel(us)
		var guilds []guildOpt
		for _, id := range m.manageableGuildIDs(us) {
			if g := m.guildSummary(id, us); g != nil {
				guilds = append(guilds, *g)
			}
		}
		d.User = &userJSON{ID: us.userID.String(), Username: us.username, Avatar: us.avatar}
		d.Level = level
		d.Guilds = guilds
		d.CSRF = us.csrfToken
		d.IsOwner = level == lvlOwner
		d.IsElevated = level == lvlElevated
		d.IsStaff = level == lvlStaff
		d.IsRegular = level == lvlRegular
		// Owner/elevated see core/global config nav. Staff still see guild nav.
		d.ShowConfig = level == lvlOwner || level == lvlElevated
		d.ShowStaff = level == lvlOwner || level == lvlElevated || level == lvlStaff
		_, ifOK := m.imageFilterAdmin()
		d.ShowImageFilter = ifOK
		_, welcomeOK := m.welcomeAdmin()
		d.ShowWelcome = welcomeOK
		_, moderationOK := m.moderationAdmin()
		d.ShowModeration = moderationOK
		_, reactionOK := m.reactionRolesAdmin()
		d.ShowReactionRoles = reactionOK
		_, levelingOK := m.levelingAdmin()
		d.ShowLeveling = levelingOK
		_, announceOK := m.announceAdmin()
		d.ShowAnnounce = announceOK
		_, recorderOK := m.recorderAdmin()
		d.ShowRecorder = recorderOK
	}
	return d
}
