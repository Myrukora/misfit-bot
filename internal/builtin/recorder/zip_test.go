package recorder

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
)

// writeZip must produce an archive the ASR pipeline can consume: a
// manifest.json plus one track per speaker, with the manifest's file names
// matching what is actually inside.
func TestWriteZipManifestMatchesContents(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, 30*24*time.Hour)
	work := filepath.Join(dir, "work", "tracks")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// Two fake spools, one per speaker.
	for _, name := range []string{"111.opus", "222.opus"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte("opusdata-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	id := "20261227T180411Z"
	now := time.Now().UTC()
	mf := manifest{
		ID:        id,
		GuildID:   "1387428632250683462",
		ChannelID: "42",
		Title:     "Staff sync",
		StartedAt: now,
		EndedAt:   now.Add(10 * time.Minute),
		StartedBy: "9",
		Reason:    "command",
		Speakers: []manifestTrack{
			{UserID: "111", Tag: "Lesha", File: "111.opus", Frames: 10, DurationS: 5, T0Offset: 0},
			{UserID: "222", Tag: "Andrey", File: "222.opus", Frames: 20, DurationS: 9, T0Offset: 1.5},
		},
	}

	path, err := s.writeZip(id, work, mf)
	if err != nil {
		t.Fatalf("writeZip: %v", err)
	}

	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()

	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"manifest.json", "tracks/111.opus", "tracks/222.opus"} {
		if !names[want] {
			t.Errorf("zip is missing %q; has %v", want, names)
		}
	}

	// The manifest must round-trip through readManifest with its speakers intact.
	got, err := s.readManifest(id)
	if err != nil {
		t.Fatalf("readManifest: %v", err)
	}
	if got.GuildID != mf.GuildID {
		t.Errorf("guild id = %q, want %q", got.GuildID, mf.GuildID)
	}
	if len(got.Speakers) != 2 {
		t.Fatalf("speakers = %d, want 2", len(got.Speakers))
	}
	var offsets []float64
	for _, sp := range got.Speakers {
		offsets = append(offsets, sp.T0Offset)
	}
	if offsets[1] != 1.5 {
		t.Errorf("t0 offsets lost in the manifest: %v", offsets)
	}
}

func TestWriteZipRefusesInvalidID(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, time.Hour)
	work := filepath.Join(dir, "work")
	_ = os.MkdirAll(work, 0o755)

	if _, err := s.writeZip("../../evil", work, manifest{}); err == nil {
		t.Fatal("writeZip accepted a traversal id")
	}
}

func TestDeleteRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir, time.Hour)
	victim := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(victim, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.delete("../keep.txt"); err == nil {
		t.Fatal("delete accepted a traversal id")
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("foreign file was deleted: %v", err)
	}
}

// The slash tree is submitted to Discord as ONE batch. A required option placed
// after an optional one makes Discord reject the entire batch (50035), which
// silently unregisters every command on the bot. Pin the shape here.
func TestSlashCommandTreeShape(t *testing.T) {
	m := &RecorderModule{}
	cmds := m.SlashCommands()
	if len(cmds) != 1 {
		t.Fatalf("expected a single /recorder command, got %d", len(cmds))
	}
	cmd := cmds[0]
	if cmd.Name != "recorder" {
		t.Fatalf("command name = %q", cmd.Name)
	}
	if cmd.Execute == nil {
		t.Fatal("command has no Execute handler")
	}
	if cmd.OwnerOnly || cmd.SuperOwnerOnly {
		t.Fatal("the tree must not be globally gated: the dispatcher gates start/stop per subcommand")
	}

	checkOptions(t, cmd.Name, cmd.Options)

	found := map[string]bool{}
	for _, opt := range cmd.Options {
		if sub, ok := opt.(discord.ApplicationCommandOptionSubCommand); ok {
			found[sub.Name] = true
		}
	}
	// Only the two archive-creating actions live here. Moving the bot between
	// channels is the core /voice command's job.
	for _, want := range []string{"start", "stop"} {
		if !found[want] {
			t.Errorf("missing subcommand %q", want)
		}
	}
	for _, gone := range []string{"join", "leave"} {
		if found[gone] {
			t.Errorf("subcommand %q should have moved to the core /voice command", gone)
		}
	}

	if !privilegedSub("start") || !privilegedSub("stop") {
		t.Error("start and stop must require staff")
	}
	if privilegedSub("join") || privilegedSub("leave") {
		t.Error("join and leave must not be gated")
	}
}

// checkOptions walks an option tree asserting no required option follows an
// optional one at the same level, and that leaves carry no subcommands.
func checkOptions(t *testing.T, path string, opts []discord.ApplicationCommandOption) {
	t.Helper()
	seenOptional := false
	for _, opt := range opts {
		name := path + "/" + optionName(opt)
		if isSubcommandGroup(opt) {
			checkOptions(t, name, subOptions(opt))
			continue
		}
		if isSubcommand(opt) {
			checkOptions(t, name, subOptions(opt))
			continue
		}
		if optionRequired(opt) {
			if seenOptional {
				t.Fatalf("%s: required option %q follows an optional one; Discord rejects the whole batch", path, optionName(opt))
			}
		} else {
			seenOptional = true
		}
	}
}

func isSubcommand(opt discord.ApplicationCommandOption) bool {
	_, ok := opt.(discord.ApplicationCommandOptionSubCommand)
	return ok
}

func isSubcommandGroup(opt discord.ApplicationCommandOption) bool {
	_, ok := opt.(discord.ApplicationCommandOptionSubCommandGroup)
	return ok
}

func subOptions(opt discord.ApplicationCommandOption) []discord.ApplicationCommandOption {
	switch v := opt.(type) {
	case discord.ApplicationCommandOptionSubCommand:
		out := make([]discord.ApplicationCommandOption, 0, len(v.Options))
		for _, o := range v.Options {
			out = append(out, o)
		}
		return out
	case discord.ApplicationCommandOptionSubCommandGroup:
		out := make([]discord.ApplicationCommandOption, 0, len(v.Options))
		for _, o := range v.Options {
			out = append(out, o)
		}
		return out
	}
	return nil
}

func optionName(opt discord.ApplicationCommandOption) string {
	switch v := opt.(type) {
	case discord.ApplicationCommandOptionSubCommand:
		return v.Name
	case discord.ApplicationCommandOptionSubCommandGroup:
		return v.Name
	}
	type named interface{ Name() string }
	_ = named(nil)
	return reflectName(opt)
}

func optionRequired(opt discord.ApplicationCommandOption) bool {
	switch v := opt.(type) {
	case discord.ApplicationCommandOptionChannel:
		return v.Required
	case discord.ApplicationCommandOptionString:
		return v.Required
	case discord.ApplicationCommandOptionInt:
		return v.Required
	case discord.ApplicationCommandOptionBool:
		return v.Required
	case discord.ApplicationCommandOptionUser:
		return v.Required
	case discord.ApplicationCommandOptionRole:
		return v.Required
	}
	return false
}

// reflectName pulls the Name field off any remaining concrete option type.
func reflectName(opt discord.ApplicationCommandOption) string {
	b, err := json.Marshal(opt)
	if err != nil {
		return "?"
	}
	var probe struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(b, &probe)
	return probe.Name
}
