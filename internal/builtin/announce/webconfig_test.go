package announce

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corecfg "github.com/misfit/bot/config"
	"github.com/misfit/bot/modules"
)

func testCore(t *testing.T) *corecfg.Config {
	t.Helper()
	dir := t.TempDir()
	cfg := &corecfg.Config{FilePath: filepath.Join(dir, "config.yml")}
	if err := corecfg.Save(cfg, dir); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	return cfg
}

func TestWebConfigSchema(t *testing.T) {
	m := &AnnounceModule{}
	schema := m.WebConfigSchema()
	want := map[string]string{
		"enabled":         modules.FieldTypeToggle,
		"allow_everyone":  modules.FieldTypeToggle,
		"audit_channel":   modules.FieldTypeChannel,
		"suppress_embeds": modules.FieldTypeToggle,
		"ttl_seconds":     modules.FieldTypeNumber,
		// Text, not pickers: the generic role/user pickers are single-select
		// and would truncate a multi-ID allowlist on every save.
		"allow_users": modules.FieldTypeText,
		"allow_roles": modules.FieldTypeText,
	}
	if len(schema) != len(want) {
		t.Fatalf("schema has %d fields, want %d", len(schema), len(want))
	}
	seen := map[string]bool{}
	for _, f := range schema {
		typ, ok := want[f.Key]
		if !ok {
			t.Errorf("unexpected field %q", f.Key)
			continue
		}
		if f.Type != typ {
			t.Errorf("%s: type = %q, want %q", f.Key, f.Type, typ)
		}
		if !f.GuildScoped || f.Scope != "guild" {
			t.Errorf("%s: not guild-scoped (Scope=%q GuildScoped=%v)", f.Key, f.Scope, f.GuildScoped)
		}
		seen[f.Key] = true
	}
	for k := range want {
		if !seen[k] {
			t.Errorf("missing field %q", k)
		}
	}
	for _, f := range schema {
		if f.Key == "ttl_seconds" {
			if f.Min == nil || *f.Min != ttlMinSeconds {
				t.Errorf("ttl min = %v, want %d", f.Min, ttlMinSeconds)
			}
			if f.Max == nil || *f.Max != ttlMaxSeconds {
				t.Errorf("ttl max = %v, want %d", f.Max, ttlMaxSeconds)
			}
		}
	}
}

func TestWebGetConfigDefaults(t *testing.T) {
	m := &AnnounceModule{core: testCore(t)}
	vals, err := m.WebGetConfig(testGuild)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	want := map[string]string{
		"enabled":         "true", // default on
		"allow_everyone":  "false",
		"audit_channel":   "",
		"suppress_embeds": "false",
		"ttl_seconds":     "300",
		"allow_users":     "",
		"allow_roles":     "",
	}
	for k, w := range want {
		if vals[k] != w {
			t.Errorf("%s = %q, want %q", k, vals[k], w)
		}
	}
	// The module is per-guild only: the global view has nothing.
	g, err := m.WebGetConfig("")
	if err != nil {
		t.Fatalf("global get: %v", err)
	}
	if len(g) != 0 {
		t.Errorf("global view = %v, want empty", g)
	}
}

func TestWebSetConfigRoundTrip(t *testing.T) {
	cfg := testCore(t)
	m := &AnnounceModule{core: cfg}

	if err := m.WebSetConfig(testGuild, "enabled", "false"); err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	vals, _ := m.WebGetConfig(testGuild)
	if vals["enabled"] != "false" {
		t.Errorf("enabled = %q, want false", vals["enabled"])
	}

	// Multi-picker values arrive newline or comma joined; duplicates collapse.
	if err := m.WebSetConfig(testGuild, "allow_users",
		"222222222222222222\n333333333333333333,222222222222222222"); err != nil {
		t.Fatalf("set allow_users: %v", err)
	}
	vals, _ = m.WebGetConfig(testGuild)
	if vals["allow_users"] != "222222222222222222\n333333333333333333" {
		t.Errorf("allow_users = %q, want deduped newline join", vals["allow_users"])
	}

	// Untouched fields round-trip alongside the change.
	s := announceGuildFor(cfg, testGuild)
	if s.Enabled {
		t.Error("enabled should still be false after setting allow_users")
	}
	if len(s.AllowUsers) != 2 {
		t.Errorf("allow_users = %v, want two ids", s.AllowUsers)
	}

	if err := m.WebSetConfig(testGuild, "ttl_seconds", "60"); err != nil {
		t.Fatalf("set ttl: %v", err)
	}
	if got := announceGuildFor(cfg, testGuild).TTL; got != 60*time.Second {
		t.Errorf("ttl = %v, want 60s", got)
	}

	if err := m.WebSetConfig(testGuild, "audit_channel", "444444444444444444"); err != nil {
		t.Fatalf("set audit_channel: %v", err)
	}
	vals, _ = m.WebGetConfig(testGuild)
	if vals["audit_channel"] != "444444444444444444" {
		t.Errorf("audit_channel = %q", vals["audit_channel"])
	}
}

func TestWebSetConfigValidation(t *testing.T) {
	cfg := testCore(t)
	m := &AnnounceModule{core: cfg}

	bad := []struct{ key, val string }{
		{"enabled", "yes"},
		{"allow_everyone", "maybe"},
		{"suppress_embeds", ""},
		{"audit_channel", "<#123>"},
		{"audit_channel", "0"},
		{"audit_channel", "null"},
		{"ttl_seconds", "10"},      // below the floor
		{"ttl_seconds", "3601"},    // above the ceiling
		{"ttl_seconds", "abc"},     // not a number
		{"allow_users", "notanid"}, // not a snowflake
		{"allow_roles", "0"},       // zero id
		{"allow_users", "22 22"},   // space inside an id
		{"nope", "whatever"},       // unknown key
	}
	for _, tc := range bad {
		if err := m.WebSetConfig(testGuild, tc.key, tc.val); err == nil {
			t.Errorf("set(%s=%q) accepted an invalid value", tc.key, tc.val)
		}
	}
	// Per-guild only: a global write is refused.
	if err := m.WebSetConfig("", "enabled", "true"); err == nil {
		t.Error("global write accepted for a per-guild module")
	}

	// Valid edge values are accepted.
	for _, tc := range []struct{ key, val string }{
		{"ttl_seconds", "0"},  // 0 means default
		{"audit_channel", ""}, // clearing the audit channel
		{"allow_users", ""},   // clearing the allowlist
		{"allow_roles", "555555555555555555"},
	} {
		if err := m.WebSetConfig(testGuild, tc.key, tc.val); err != nil {
			t.Errorf("set(%s=%q) refused a valid value: %v", tc.key, tc.val, err)
		}
	}
	// A nil-core module must not panic on reads or writes.
	nilCore := &AnnounceModule{}
	if _, err := nilCore.WebGetConfig(testGuild); err != nil {
		t.Errorf("nil-core get: %v", err)
	}
	if err := nilCore.WebSetConfig(testGuild, "enabled", "true"); err == nil {
		t.Error("nil-core write accepted")
	}
}

func TestWebSetConfigPersistsToDisk(t *testing.T) {
	cfg := testCore(t)
	m := &AnnounceModule{core: cfg}
	if err := m.WebSetConfig(testGuild, "enabled", "false"); err != nil {
		t.Fatalf("set: %v", err)
	}
	raw, err := os.ReadFile(cfg.FilePath)
	if err != nil {
		t.Fatalf("read config.yml: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, testGuild) || !strings.Contains(body, "enabled: false") {
		t.Errorf("config.yml missing the written entry:\n%s", body)
	}
	// A fresh load from the same directory sees the change: the write went
	// to disk, not just memory.
	dir := filepath.Dir(cfg.FilePath)
	fresh, err := corecfg.Load(dir)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	g, ok := fresh.GetAnnounce().Guilds[testGuild]
	if !ok {
		t.Fatal("guild entry missing after reload")
	}
	if g.Enabled == nil || *g.Enabled {
		t.Errorf("enabled = %v after reload, want pointer to false", g.Enabled)
	}
}
