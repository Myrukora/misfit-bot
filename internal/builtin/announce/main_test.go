package announce

import "testing"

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
	if cmds := m.SlashCommands(); len(cmds) != 0 {
		t.Errorf("skeleton SlashCommands() = %d, want 0 until the command tasks land", len(cmds))
	}
}
