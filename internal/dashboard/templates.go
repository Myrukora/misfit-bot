package dashboard

import (
	"embed"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"math"
	"strings"
	"time"
)

//go:embed web/templates/*.html
var templateFiles embed.FS

//go:embed web/static
var staticFiles embed.FS

type templateBundle struct {
	tmpl *template.Template
}

// renderData is the shared context passed to every page template.
type renderData struct {
	Bot       string // dynamic bot name (gateway self-user → Dev Portal app name → config)
	BotAvatar string // bot avatar URL (may be empty)
	User      *userJSON
	Level     string
	Guilds    []guildOpt
	CSRF      string
	// AssetVersion is appended to /static URLs (?v=…) so a release busts the
	// browser cache — embedded assets carry no mtime/ETag.
	AssetVersion string
	Page         string // page title
	Content      any    // page-specific payload
	ShowConfig   bool   // owner/elevated: show core config nav
	ShowStaff    bool   // staff+: show guild nav
	IsOwner      bool
	IsElevated   bool
	IsStaff      bool
	IsRegular    bool
	ShowSidebar  bool // false = standalone page (login/setup): no sidebar/topbar
	Raw          bool
	// Gated: the gateway lacks the Server Members intent, so the dashboard is
	// restricted to the owner and elevated users. The header renders a notice.
	Gated bool
	// ShowImageFilter: the imagefilter module is loaded — server-scoped
	// sidebars render its tab (the page itself still guards staff access).
	ShowImageFilter bool
	// ShowWelcome: the welcome builtin is loaded — server sidebars render the
	// Welcome tab (the page itself still guards staff access).
	ShowWelcome bool
	// ShowModeration: the moderation builtin is loaded — server sidebars render
	// the Moderation tab (the page itself still guards staff access).
	ShowModeration bool
	// ShowReactionRoles: the reactionroles builtin is loaded — server sidebars
	// render the Reaction Roles tab (the page itself still guards staff access).
	ShowReactionRoles bool
	// ShowLeveling: the leveling builtin is loaded — server sidebars render the
	// Leveling tab (the page itself still guards staff access).
	ShowLeveling bool
	// ShowAnnounce: the announce builtin is loaded — server sidebars render the
	// Announce history tab (the page itself still guards staff access).
	ShowAnnounce bool
	// ShowRecorder: the recorder builtin is loaded — server sidebars render the
	// Recordings tab.
	ShowRecorder bool
	// GuildID/GuildName scope the sidebar to ONE server: when GuildID is set,
	// header.html renders the server-scoped sidebar (server name + back-to-servers
	// + Commands/Tickets/Modules/Server info) instead of the global nav. Empty
	// GuildID = top-level page (global sidebar).
	GuildID   string
	GuildName string
}

var tmplFuncs = template.FuncMap{
	"join":         strings.Join,
	"joinOr":       joinOr,
	"yesno":        yesno,
	"csvContains":  csvContains,
	"pageTitle":    pageTitle,
	"initial":      initial,
	"dict":         dict,
	"dateHuman":    dateHuman,
	"substrUpper":  substrUpper,
	"fileBase":     fileBase,
	"hasSuffix":    strings.HasSuffix,
	"versionLabel": versionLabel,
	// Leaderboard bars: width as a share of the largest value in the set.
	"pctOf": func(v, max int64) int {
		if max <= 0 {
			return 0
		}
		return int(math.Round(float64(v) / float64(max) * 100))
	},
}

// dateHuman renders a time in a short human format for tables/transcripts.
func dateHuman(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format("Jan 2, 2006 15:04")
}

// substrUpper returns the first n runes upper-cased (avatar initials).
func substrUpper(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) == 0 {
		return "?"
	}
	if n > len(r) {
		n = len(r)
	}
	return strings.ToUpper(string(r[:n]))
}

// fileBase returns the final path element (LocalPath → filename for URLs).
func fileBase(path string) string {
	if i := strings.LastIndexAny(path, "/\\"); i >= 0 {
		return path[i+1:]
	}
	return path
}

// dict builds a map from key/value pairs for template partials that need
// more context than their own data (e.g. {{template "cmdarg" (dict "Arg" . "Ctx" $.Content)}}).
func dict(kv ...any) map[string]any {
	m := make(map[string]any, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			continue
		}
		m[key] = kv[i+1]
	}
	return m
}

// csvContains reports whether opt appears in the multi-select value (options
// are separated by commas or newlines — newlines let values contain commas,
// e.g. the dashboard's "Guild Name, Inc. (id)" allowed-guild labels).
func csvContains(csv, opt string) bool {
	for _, sep := range []string{",", "\n"} {
		for _, p := range strings.Split(csv, sep) {
			if strings.TrimSpace(p) == opt {
				return true
			}
		}
	}
	return false
}

// joinOr joins s with sep, or returns or when s is empty.
func joinOr(s []string, sep, or string) string {
	if len(s) == 0 {
		return or
	}
	return strings.Join(s, sep)
}

// yesno renders a boolean as ✅ or ⛔.
func yesno(b bool) string {
	if b {
		return "✅"
	}
	return "⛔"
}

// pageTitle maps a page name to its display title for the topbar and <title>.
func pageTitle(page string) string {
	switch page {
	case "index":
		return "Overview"
	case "login":
		return "Login"
	case "setup":
		return "Setup"
	case "gcommands":
		return "Commands"
	case "gtickets":
		return "Tickets"
	case "gmodules":
		return "Modules"
	case "gwelcome":
		return "Welcome"
	case "gmoderation":
		return "Moderation"
	case "greactionroles":
		return "Reaction Roles"
	case "gleveling":
		return "Leveling"
	case "gannounce":
		return "Announce"
	case "grecorder":
		return "Recordings"
	case "modules":
		return "Modules"
	case "settings":
		return "Settings"
	case "configuration":
		return "Configuration"
	case "servers":
		return "Servers"
	case "permissions":
		return "Permissions"
	case "logs":
		return "Logs"
	case "audit":
		return "Audit Log"
	case "config":
		return "Configuration"
	case "imagefilter":
		return "Image Filter"
	}
	if page == "" {
		return "Dashboard"
	}
	return strings.ToUpper(page[:1]) + page[1:]
}

// initial returns the first rune of s for avatar fallbacks ("✦" when empty).
func initial(s string) string {
	if s == "" {
		return "✦"
	}
	return string([]rune(s)[0])
}

// loadTemplates parses all embedded page templates with the shared FuncMap.
func loadTemplates() (*templateBundle, error) {
	tmpl, err := template.New("").Funcs(tmplFuncs).ParseFS(templateFiles, "web/templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	return &templateBundle{tmpl: tmpl}, nil
}

// render executes the named page template with the shared renderData.
func (b *templateBundle) render(w io.Writer, page string, data renderData) error {
	if data.Page == "" {
		data.Page = page
	}
	return b.tmpl.ExecuteTemplate(w, page, data)
}

// fragment renders a named template with arbitrary data (live-update
// fragments: ticket cards, the conversation, …).
func (b *templateBundle) fragment(name string, data any) (string, error) {
	var sb strings.Builder
	if err := b.tmpl.ExecuteTemplate(&sb, name, data); err != nil {
		return "", err
	}
	return sb.String(), nil
}

// staticFS returns the embedded static subtree rooted at "web/static".
// A broken embed layout is a build defect; returning an error FS keeps the bot
// alive and surfaces the failure as a normal 500 instead of panicking inside
// the dashboard's startup path.
func staticSubFS() fs.FS {
	sub, err := fs.Sub(staticFiles, "web/static")
	if err != nil {
		return errorFS{err: err}
	}
	return sub
}

// errorFS is an fs.FS whose Open always fails with err.
type errorFS struct{ err error }

func (e errorFS) Open(string) (fs.File, error) { return nil, e.err }
