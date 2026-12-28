package recorder

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/misfit/bot/modules"
)

// A spool must write the exact length-prefixed framing that disgo's
// voice.NewOpusReader consumes: uint32 little-endian length, then the frame.
// If this drifts, every downstream decoder reads garbage.
func TestSpoolWriterFraming(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tracks", "1.opus")
	w, err := newSpoolWriter(path)
	if err != nil {
		t.Fatalf("newSpoolWriter: %v", err)
	}
	start := time.Now()
	// Real Opus packets: the spool refuses anything that fails framing
	// validation, so arbitrary bytes would be dropped and this test would be
	// measuring nothing.
	frames := [][]byte{testOpusFrame(4), testOpusFrame(8), testOpusFrame(2)}
	for i, f := range frames {
		if err := w.write(f, uint16(i+1), start.Add(time.Duration(i)*20*time.Millisecond)); err != nil {
			t.Fatalf("write frame %d: %v", i, err)
		}
	}
	n, nbytes, dur, _ := w.stats()
	if n != 3 {
		t.Fatalf("frames = %d, want 3", n)
	}
	wantBytes := 4 + 8 + 2
	if nbytes != wantBytes {
		t.Fatalf("payload bytes = %d, want %d", nbytes, wantBytes)
	}
	if dur <= 0 {
		t.Fatalf("duration = %v, want > 0", dur)
	}
	if err := w.close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// 3 length prefixes + payload.
	if len(raw) != wantBytes+3*4 {
		t.Fatalf("file size = %d, want %d", len(raw), wantBytes+3*4)
	}
	// First frame length must be 4 in little-endian.
	if raw[0] != 4 || raw[1] != 0 || raw[2] != 0 || raw[3] != 0 {
		t.Fatalf("first length prefix = %v, want 04 00 00 00", raw[:4])
	}
	if !bytes.Equal(raw[4:8], frames[0]) {
		t.Fatalf("first frame = %x, want %x", raw[4:8], frames[0])
	}
}

// A reordered or duplicated packet must be dropped, not appended: a decoder that
// sees time go backwards emits a click instead of speech.
func TestSpoolWriterDropsOutOfOrderFrames(t *testing.T) {
	dir := t.TempDir()
	w, err := newSpoolWriter(filepath.Join(dir, "1.opus"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	now := time.Now()

	if err := w.write([]byte("one"), 10, now); err != nil {
		t.Fatal(err)
	}
	// Older sequence: dropped.
	if err := w.write([]byte("stale"), 9, now); err != nil {
		t.Fatal(err)
	}
	// Duplicate: dropped.
	if err := w.write([]byte("dup"), 10, now); err != nil {
		t.Fatal(err)
	}
	// Newer: kept.
	if err := w.write([]byte("two"), 11, now); err != nil {
		t.Fatal(err)
	}

	n, _, _, _ := w.stats()
	if n != 2 {
		t.Fatalf("frames = %d, want 2 (stale and duplicate dropped)", n)
	}
}

func TestSeqAfterHandlesWraparound(t *testing.T) {
	if !seqAfter(5, 4) {
		t.Error("5 should follow 4")
	}
	if seqAfter(4, 5) {
		t.Error("4 must not follow 5")
	}
	if !seqAfter(0, 65535) {
		t.Error("wraparound 0 after 65535 should count as newer")
	}
	if seqAfter(65535, 0) {
		t.Error("65535 must not be treated as newer than 0")
	}
}

// closeAllSpools must drop a track that never produced audio, so the zip does
// not carry empty files.
func TestCloseAllSpoolsSkipsEmptyTracks(t *testing.T) {
	dir := t.TempDir()
	sess := &session{
		workDir: dir,
		tracks:  make(map[string]*speakerTrack),
		t0:      time.Now().Add(-time.Minute),
	}
	// One speaker with audio.
	live, err := newSpoolWriter(filepath.Join(dir, "tracks", "1.opus"))
	if err != nil {
		t.Fatal(err)
	}
	if err := live.write([]byte("x"), 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	sess.tracks["1"] = &speakerTrack{Tag: "live", File: "tracks/1.opus", Spool: live}

	// One speaker whose spool was opened but never written.
	empty, err := newSpoolWriter(filepath.Join(dir, "tracks", "2.opus"))
	if err != nil {
		t.Fatal(err)
	}
	sess.tracks["2"] = &speakerTrack{Tag: "empty", File: "tracks/2.opus", Spool: empty}

	out := sess.closeAllSpools()
	if len(out) != 1 {
		t.Fatalf("manifest tracks = %d, want 1 (empty track dropped)", len(out))
	}
	if out[0].Tag != "live" {
		t.Fatalf("kept %q, want the track that had audio", out[0].Tag)
	}
	if _, err := os.Stat(filepath.Join(dir, "tracks", "2.opus")); !os.IsNotExist(err) {
		t.Errorf("empty spool file was left on disk (err=%v)", err)
	}
}

// The per-guild settings file is built from a guild id that arrives over HTTP.
// A non-numeric or wrong-length id must never be accepted.
func TestValidateGuildID(t *testing.T) {
	good := []string{"1387428632250683462", "1459207208591032442"}
	for _, g := range good {
		if err := validateGuildID(g); err != nil {
			t.Errorf("validateGuildID(%q) = %v, want nil", g, err)
		}
	}
	bad := []string{"", "..", "../etc", "abc", "1387428632250683462/../x", "null", "1e5"}
	for _, g := range bad {
		if err := validateGuildID(g); err == nil {
			t.Errorf("validateGuildID(%q) = nil, want an error", g)
		}
	}
}

// Defaults must hold when nothing is configured, and a configured value must win.
func TestSettingsDefaultsAndOverride(t *testing.T) {
	dir := t.TempDir()
	m := &RecorderModule{ctx: &modules.Context{DataDir: dir}}

	if got := m.retentionDays("1387428632250683462"); got != defaultRetentionDays {
		t.Errorf("default retention = %d, want %d", got, defaultRetentionDays)
	}
	if got := m.autostopGrace("1387428632250683462"); got != defaultAutostopGraceSecs*time.Second {
		t.Errorf("default grace = %v, want %vs", got, defaultAutostopGraceSecs)
	}
	if !m.enabled("1387428632250683462") {
		t.Error("recorder should be enabled by default")
	}

	if err := m.setGuildSetting("1387428632250683462", cfgKeyRetention, "7"); err != nil {
		t.Fatalf("setGuildSetting: %v", err)
	}
	if got := m.retentionDays("1387428632250683462"); got != 7 {
		t.Errorf("retention after set = %d, want 7", got)
	}
	// A different guild keeps the default.
	if got := m.retentionDays("1459207208591032442"); got != defaultRetentionDays {
		t.Errorf("other guild inherited the override: %d", got)
	}
}
