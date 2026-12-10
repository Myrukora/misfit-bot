package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/disgoorg/snowflake/v2"

	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

// announceFakeManager answers the inline Get(string) (Module, bool)
// assertion announceAdmin makes on the module manager.
type announceFakeManager struct{ mod modules.Module }

func (f *announceFakeManager) Get(name string) (modules.Module, bool) {
	if f.mod != nil && name == "announce" {
		return f.mod, true
	}
	return nil, false
}

// announceFakeModule is the dashboard surface stub: the route only needs
// AnnounceAdmin. The embedded nil Module interface satisfies the manager's
// return type without implementing the rest; nothing calls it.
type announceFakeModule struct {
	modules.Module
	recs []modules.AnnounceRecord
}

func (f *announceFakeModule) AnnounceHistory(guildID string) []modules.AnnounceRecord { return f.recs }

type announceTestBot struct {
	commands.Interface
	owner string
	mgr   *announceFakeManager
}

func (b *announceTestBot) IsOwner(id string) bool        { return id == b.owner }
func (b *announceTestBot) IsElevated(string) bool        { return false }
func (b *announceTestBot) MemberIntentEnabled() bool     { return true }
func (b *announceTestBot) GetGuildOwnerID(string) string { return "" }
func (b *announceTestBot) GetModuleManager() interface{} { return b.mgr }

func announceRoute(t *testing.T, m *DashboardModule, us *userSession, parts []string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/guilds/"+parts[1]+"/announce/history", nil)
	if us != nil {
		r = r.WithContext(setSession(context.Background(), us))
	}
	w := httptest.NewRecorder()
	m.routeAnnounceAPI(w, r, http.MethodGet, parts)
	return w
}

// TestAnnounceHistoryRouteAuth covers the Task 15 endpoint verification:
// the guild guard's guarantees (session, manage rights, id validation) hold
// at the route itself, and the manager gets the records as JSON. The CSRF
// side is the dispatcher's job (guildAPIGuard) and is covered by
// guildapi_guard_test.go, which now includes the announce subtree.
func TestAnnounceHistoryRouteAuth(t *testing.T) {
	mgr := &announceFakeManager{mod: &announceFakeModule{recs: []modules.AnnounceRecord{
		{ID: 1, GuildID: "100", ChannelID: "200", TargetID: "300", MessageIDs: []string{"500"}, Body: "hello"},
	}}}
	m := &DashboardModule{bot: &announceTestBot{owner: "1", mgr: mgr}}
	good := []string{"guilds", "100", "announce", "history"}
	owner := &userSession{userID: snowflake.ID(1)}

	if w := announceRoute(t, m, nil, good); w.Code != http.StatusUnauthorized {
		t.Fatalf("no session: status = %d, want 401", w.Code)
	}
	other := &userSession{userID: snowflake.ID(2)}
	if w := announceRoute(t, m, other, good); w.Code != http.StatusForbidden {
		t.Fatalf("non-manager: status = %d, want 403", w.Code)
	}
	// Invalid guild id is refused before any store access.
	bad := []string{"guilds", "..", "announce", "history"}
	if w := announceRoute(t, m, owner, bad); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid guild: status = %d, want 400", w.Code)
	}
	unknown := []string{"guilds", "100", "announce", "nope"}
	if w := announceRoute(t, m, owner, unknown); w.Code != http.StatusNotFound {
		t.Fatalf("unknown sub: status = %d, want 404", w.Code)
	}

	w := announceRoute(t, m, owner, good)
	if w.Code != http.StatusOK {
		t.Fatalf("manager: status = %d, want 200", w.Code)
	}
	var resp struct {
		Records []modules.AnnounceRecord `json:"records"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Records) != 1 || resp.Records[0].ID != 1 || resp.Records[0].Body != "hello" {
		t.Errorf("records = %+v, want the one canned record", resp.Records)
	}

	// Module not loaded: clean 404, not a panic.
	m2 := &DashboardModule{bot: &announceTestBot{owner: "1", mgr: &announceFakeManager{}}}
	if w := announceRoute(t, m2, owner, good); w.Code != http.StatusNotFound {
		t.Fatalf("module missing: status = %d, want 404", w.Code)
	}
}

// TestAnnounceInGuildSubtree pins the ACL listing: the announce subtree must
// stay behind guildAPIGuard in the dispatcher.
func TestAnnounceInGuildSubtree(t *testing.T) {
	if !isGuildModuleSubtree("announce") {
		t.Fatal("announce missing from isGuildModuleSubtree; the history endpoint would bypass guildAPIGuard")
	}
}
