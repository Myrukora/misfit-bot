package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestAnnounceSectionRoundTrip pins the announce: section's storage
// semantics: per-guild entries survive save/load, an entry without an
// `enabled` key comes back as nil (default-on), and an explicit
// `enabled: false` comes back as a pointer to false. The *bool split is the
// whole point of default-on: absent and explicit-false must stay
// distinguishable after a round trip.
func TestAnnounceSectionRoundTrip(t *testing.T) {
	dir := t.TempDir()
	yamlDoc := "" +
		"bot:\n" +
		"    owner_id: '123'\n" +
		"announce:\n" +
		"    guilds:\n" +
		"        '111':\n" +
		"            allow_everyone: true\n" +
		"            audit_channel: '222'\n" +
		"            ttl_seconds: 600\n" +
		"            allow_users:\n" +
		"                - '333'\n" +
		"            allow_roles:\n" +
		"                - '444'\n" +
		"        '555':\n" +
		"            enabled: false\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte(yamlDoc), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	g, ok := cfg.Announce.Guilds["111"]
	if !ok {
		t.Fatal("guild 111 missing after load")
	}
	if g.Enabled != nil {
		t.Errorf("guild 111 enabled = %v, want nil (absent key = default enabled)", *g.Enabled)
	}
	if !g.AllowEveryone || g.AuditChannel != "222" || g.TTLSeconds != 600 {
		t.Errorf("guild 111 settings not persisted: %+v", g)
	}
	if len(g.AllowUsers) != 1 || g.AllowUsers[0] != "333" || len(g.AllowRoles) != 1 || g.AllowRoles[0] != "444" {
		t.Errorf("guild 111 allowlists not persisted: users=%v roles=%v", g.AllowUsers, g.AllowRoles)
	}

	g2, ok := cfg.Announce.Guilds["555"]
	if !ok {
		t.Fatal("guild 555 missing after load")
	}
	if g2.Enabled == nil || *g2.Enabled {
		t.Errorf("guild 555 enabled = %v, want pointer to false", g2.Enabled)
	}

	// An unconfigured guild has no entry at all; resolution to enabled
	// happens on the module side (announceGuildFor).
	if _, ok := cfg.Announce.Guilds["999"]; ok {
		t.Error("unconfigured guild 999 should have no entry")
	}
}

// TestSetAnnounceRollsBackOnSaveFailure mirrors the imagefilter integrity
// rule: a section that could not be written must not linger in memory (a
// later Save would otherwise persist it).
func TestSetAnnounceRollsBackOnSaveFailure(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatalf("plant file: %v", err)
	}
	cfg := &Config{FilePath: filepath.Join(blocked, "config.yml")}
	on := true
	cfg.Announce = AnnounceConfig{Guilds: map[string]AnnounceGuild{"111": {Enabled: &on}}}

	off := false
	if err := cfg.SetAnnounce(AnnounceConfig{Guilds: map[string]AnnounceGuild{"111": {Enabled: &off}}}); err == nil {
		t.Fatal("SetAnnounce should fail when the config cannot be written")
	}
	got := cfg.GetAnnounce().Guilds["111"]
	if got.Enabled == nil || !*got.Enabled {
		t.Errorf("enabled = %v, want the previous pointer-to-true after a failed save", got.Enabled)
	}
}

// TestGetAnnounceDeepCopies guards the live config against mutation through
// a returned section: the allowlist slices and the Enabled pointer are
// copied, not shared.
func TestGetAnnounceDeepCopies(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{FilePath: filepath.Join(dir, "config.yml")}
	on := true
	cfg.Announce = AnnounceConfig{Guilds: map[string]AnnounceGuild{
		"111": {Enabled: &on, AllowUsers: []string{"333"}, AllowRoles: []string{"444"}},
	}}
	if err := Save(cfg, dir); err != nil {
		t.Fatalf("save: %v", err)
	}

	g := cfg.GetAnnounce().Guilds["111"]
	g.AllowUsers[0] = "tampered"
	g.AllowRoles = append(g.AllowRoles, "tampered")
	*g.Enabled = false

	fresh := cfg.GetAnnounce().Guilds["111"]
	if fresh.AllowUsers[0] != "333" || len(fresh.AllowRoles) != 1 || !*fresh.Enabled {
		t.Errorf("live config mutated through the returned copy: %+v", fresh)
	}
}
