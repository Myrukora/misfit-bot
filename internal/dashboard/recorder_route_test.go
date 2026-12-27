package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/oauth2"
	"github.com/disgoorg/snowflake/v2"
	"github.com/misfit/bot/commands"
	"github.com/misfit/bot/modules"
)

// fakeRecorder stands in for the recorder builtin's admin surface.
type fakeRecorder struct {
	recordings []modules.RecordingInfo
	opened     string
	deleted    string
	openErr    error
}

func (f *fakeRecorder) RecorderList(string) []modules.RecordingInfo { return f.recordings }

func (f *fakeRecorder) RecorderOpen(_, id string) (modules.ReadSeekCloser, int64, error) {
	if f.openErr != nil {
		return nil, 0, f.openErr
	}
	f.opened = id
	body := []byte("PK\x03\x04fakezip")
	return nopReadSeekCloser{bytes.NewReader(body)}, int64(len(body)), nil
}

func (f *fakeRecorder) RecorderDelete(_, id string) error {
	f.deleted = id
	return nil
}

type nopReadSeekCloser struct{ *bytes.Reader }

func (nopReadSeekCloser) Close() error { return nil }

var _ modules.RecorderAdmin = (*fakeRecorder)(nil)

// recorderGetter stands in for *modules.Manager for the recorder routes.
type recorderGetter struct{ mod modules.Module }

func (g recorderGetter) Get(name string) (modules.Module, bool) {
	if name != "recorder" || g.mod == nil {
		return nil, false
	}
	return g.mod, true
}

// recorderTestBot supplies the two things the recorder routes touch: the
// ownership check (IsOwner) and the module manager lookup.
// recorderTestBot embeds commands.Interface so it satisfies the whole surface;
// only the methods the recorder routes actually reach are overridden.
type recorderTestBot struct {
	commands.Interface
	owner string
	admin modules.Module
}

func (b *recorderTestBot) IsOwner(id string) bool    { return id == b.owner }
func (b *recorderTestBot) IsElevated(string) bool    { return false }
func (b *recorderTestBot) GetModuleManager() any     { return recorderGetter{mod: b.admin} }
func (b *recorderTestBot) MemberIntentEnabled() bool { return true }

// A download must be an attachment with a .zip name, and must reach the store.
func TestRecorderDownloadIsAnAttachment(t *testing.T) {
	rec := &fakeRecorder{}
	m, cookie := recorderTestModule(t, rec)

	w := doAPI(m, cookie, http.MethodGet,
		"/api/guilds/1387428632250683462/recorder/20261227T180411Z/download", "")

	if rec.opened != "20261227T180411Z" {
		t.Fatalf("download did not reach the store (opened=%q); status=%d body=%s",
			rec.opened, w.Code, w.Body.String())
	}
	cd := w.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".zip") {
		t.Fatalf("Content-Disposition = %q, want an attachment with a .zip name", cd)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

func TestRecorderDownloadMissingIs404(t *testing.T) {
	m, cookie := recorderTestModule(t, &fakeRecorder{openErr: errRecorderGone})
	w := doAPI(m, cookie, http.MethodGet,
		"/api/guilds/1387428632250683462/recorder/20261227T180411Z/download", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", w.Code, w.Body.String())
	}
}

func TestRecorderListShape(t *testing.T) {
	m, cookie := recorderTestModule(t, &fakeRecorder{
		recordings: []modules.RecordingInfo{{ID: "20261227T180411Z", Title: "Staff sync", Reason: "command"}},
	})
	w := doAPI(m, cookie, http.MethodGet, "/api/guilds/1387428632250683462/recorder", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	var body struct {
		Recordings []modules.RecordingInfo `json:"recordings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, w.Body.String())
	}
	if len(body.Recordings) != 1 || body.Recordings[0].ID != "20261227T180411Z" {
		t.Fatalf("unexpected payload: %+v", body.Recordings)
	}
}

// A traversal id must not reach the store, and must not return 200.
func TestRecorderDeleteRejectsTraversal(t *testing.T) {
	rec := &fakeRecorder{}
	m, cookie := recorderTestModule(t, rec)

	doAPI(m, cookie, http.MethodDelete,
		"/api/guilds/1387428632250683462/recorder/..%2F..%2Fetc%2Fpasswd", "")

	if rec.deleted != "" {
		t.Fatalf("a traversal id reached the store: %q", rec.deleted)
	}
}

// An invalid guild id is refused before the module is consulted.
func TestRecorderRejectsInvalidGuild(t *testing.T) {
	m, cookie := recorderTestModule(t, &fakeRecorder{})
	w := doAPI(m, cookie, http.MethodGet, "/api/guilds/notaguild/recorder", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", w.Code, w.Body.String())
	}
}

// stubRecorderModule is a modules.Module that also implements RecorderAdmin via
// an embedded fake, so the manager lookup and the type assertion both succeed.
type stubRecorderModule struct{ *fakeRecorder }

func (s *stubRecorderModule) Name() string                           { return "recorder" }
func (s *stubRecorderModule) Version() string                        { return "test" }
func (s *stubRecorderModule) Description() string                    { return "stub" }
func (s *stubRecorderModule) Author() string                         { return "test" }
func (s *stubRecorderModule) OnLoad(*modules.Context) error          { return nil }
func (s *stubRecorderModule) OnUnload() error                        { return nil }
func (s *stubRecorderModule) Dependencies() []string                 { return nil }
func (s *stubRecorderModule) SlashCommands() []commands.SlashCommand { return nil }

// recorderTestModule builds a dashboard whose recorder admin is the fake, with a
// signed owner session — the same harness the imagefilter routes use.
func recorderTestModule(t *testing.T, rec *fakeRecorder) (*DashboardModule, string) {
	t.Helper()
	m := &DashboardModule{
		bot:      &recorderTestBot{owner: "1", admin: &stubRecorderModule{rec}},
		botName:  "TestBot",
		cfg:      &DashboardConfig{SessionSecret: "test-secret", Listen: "127.0.0.1:0"},
		client:   &bot.Client{},
		oauth:    oauth2.New(snowflake.ID(1), "sec"),
		sessions: newSessionStore(),
		logger:   deadlockLogger{},
		dataDir:  t.TempDir(),
	}
	key := "rec-sess-key"
	m.sessions.put(key, &userSession{
		userID:    snowflake.ID(1),
		username:  "owner",
		csrfToken: "tok",
		expiresAt: time.Now().Add(time.Hour),
		oauth:     oauth2.Session{AccessToken: "t", Expiration: time.Now().Add(time.Hour)},
	})
	return m, m.signCookie(key)
}

type errString string

func (e errString) Error() string { return string(e) }

const errRecorderGone = errString("recording not found")
