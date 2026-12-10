package announce

import (
	"testing"

	"github.com/disgoorg/disgo/discord"

	"github.com/misfit/bot/commands"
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
	if len(cmds) != 2 {
		t.Fatalf("SlashCommands() = %d entries, want 2 (/announce, /say)", len(cmds))
	}
	byName := map[string]commands.SlashCommand{}
	for _, c := range cmds {
		byName[c.Name] = c
	}
	ann, ok := byName["announce"]
	if !ok {
		t.Fatal("/announce missing from SlashCommands()")
	}
	if ann.RequiredPerm != discord.PermissionManageMessages {
		t.Errorf("/announce perms = %d, want the ManageMessages gate", ann.RequiredPerm)
	}
	if len(ann.Options) != 1 {
		t.Errorf("/announce options = %+v, want exactly one required option", ann.Options)
	} else if opt, ok := ann.Options[0].(discord.ApplicationCommandOptionChannel); !ok || !opt.Required {
		t.Errorf("/announce option[0] = %T, want a required channel option", ann.Options[0])
	}
	say, ok := byName["say"]
	if !ok {
		t.Fatal("/say missing from SlashCommands()")
	}
	if say.RequiredPerm != discord.PermissionManageMessages {
		t.Errorf("/say perms = %d, want the ManageMessages gate", say.RequiredPerm)
	}
}
