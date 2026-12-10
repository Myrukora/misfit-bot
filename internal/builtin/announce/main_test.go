package announce

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
)

// TestModuleMetadata guards the values the manager keys on: Name is the
// enabled_modules config key and the data-dir folder, so a rename here would
// silently orphan an install's settings and disable the module.
func TestModuleMetadata(t *testing.T) {
	m := New()
	if m.Name() != "announce" {
		t.Errorf("Name() = %q, want \"announce\"", m.Name())
	}
	if m.Version() == "" {
		t.Error("Version() empty")
	}
	cmds := m.SlashCommands()
	if len(cmds) != 1 {
		t.Fatalf("SlashCommands() = %d entries, want 1 (/say)", len(cmds))
	}
	if cmds[0].Name != "say" || cmds[0].RequiredPerm != discord.PermissionManageMessages {
		t.Errorf("/say = name %q, perms %d; want name \"say\" with the ManageMessages gate", cmds[0].Name, cmds[0].RequiredPerm)
	}
}
