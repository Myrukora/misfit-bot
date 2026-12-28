package recorder

import (
	"os"
	"testing"
	"time"
)

// A synthetic packet that is structurally impossible: TOC 0x32 declares code 2,
// so it needs a length byte plus two frames. The length byte says 50 but only
// 48 bytes follow. This is byte-for-byte the corruption seen in the field.
func TestOpusSamplesRejectsRepeatedByteFrame(t *testing.T) {
	bad := make([]byte, 50)
	for i := range bad {
		bad[i] = 0x32
	}
	if _, err := opusSamples(bad); err == nil {
		t.Fatal("a 50-byte 0x32 filler frame passed validation")
	}
}

func TestOpusSamplesRejectsEmptyAndOversize(t *testing.T) {
	if _, err := opusSamples(nil); err == nil {
		t.Error("nil packet passed")
	}
	if _, err := opusSamples([]byte{}); err == nil {
		t.Error("empty packet passed")
	}
	huge := make([]byte, maxOpusPacket+1)
	huge[0] = 0x78
	if _, err := opusSamples(huge); err == nil {
		t.Error("oversize packet passed")
	}
}

// A well-formed 20 ms CELT-fullband packet: config 15, code 0.
func TestOpusSamplesAcceptsCode0(t *testing.T) {
	pkt := append([]byte{0x78}, make([]byte, 100)...)
	n, err := opusSamples(pkt)
	if err != nil {
		t.Fatalf("valid code 0 packet rejected: %v", err)
	}
	if n != 960 {
		t.Fatalf("code 0 20ms packet reported %d samples, want 960", n)
	}
}

func TestOpusSamplesAcceptsCode1(t *testing.T) {
	// config 15 (20ms), code 1 -> two 20ms frames
	pkt := append([]byte{0x79}, make([]byte, 100)...)
	n, err := opusSamples(pkt)
	if err != nil {
		t.Fatalf("valid code 1 packet rejected: %v", err)
	}
	if n != 1920 {
		t.Fatalf("code 1 reported %d samples, want 1920", n)
	}
	// odd payload is impossible
	if _, err := opusSamples(append([]byte{0x79}, make([]byte, 99)...)); err == nil {
		t.Error("code 1 with odd payload passed")
	}
}

func TestOpusSamplesAcceptsCode2(t *testing.T) {
	// config 15 (20ms), code 2: length byte 40, then 40 + 40 bytes
	pkt := make([]byte, 0, 82)
	pkt = append(pkt, 0x7A)
	pkt = append(pkt, 40)
	pkt = append(pkt, make([]byte, 80)...)
	n, err := opusSamples(pkt)
	if err != nil {
		t.Fatalf("valid code 2 packet rejected: %v", err)
	}
	if n != 1920 {
		t.Fatalf("code 2 reported %d samples, want 1920", n)
	}
	// declared length longer than the packet
	over := append([]byte{0x7A, 90}, make([]byte, 80)...)
	if _, err := opusSamples(over); err == nil {
		t.Error("code 2 with an over-long first frame passed")
	}
}

// Every frame in a real capture must be classified correctly. The reference is
// libopus itself: this validator must reject EXACTLY the packets libopus calls
// "corrupted stream" and accept every packet libopus decodes.
//
// This is the strongest available check without shipping libopus into the
// program, and it caught a wrong assumption while being written: only 9 of the
// 24 bad frames were the obvious 0x32 filler; the other 15 are burst damage
// that is equally invalid but not visually recognisable.
func TestOpusSamplesAgainstRealCapture(t *testing.T) {
	const path = "/home/sam/.hermes/cache/scratch/reccap/tracks/685115072426803238.opus"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("capture not present: %v", err)
	}

	var frames [][]byte
	for i := 0; i+4 <= len(data); {
		n := int(uint32(data[i]) | uint32(data[i+1])<<8 | uint32(data[i+2])<<16 | uint32(data[i+3])<<24)
		i += 4
		if n == 0 || i+n > len(data) {
			t.Fatalf("framing broken at offset %d", i)
		}
		frames = append(frames, data[i:i+n])
		i += n
	}
	if len(frames) != 517 {
		t.Fatalf("parsed %d frames, want 517", len(frames))
	}

	// The exact set libopus reports as "corrupted stream" for this capture,
	// measured with opus_decode() against a fresh decoder per packet.
	libopusRejects := map[int]bool{
		16: true, 18: true, 20: true, 64: true, 96: true,
		185: true, 186: true, 187: true, 221: true,
		250: true, 252: true, 254: true,
		337: true, 338: true, 339: true, 369: true, 371: true, 376: true,
		409: true, 425: true, 468: true, 476: true, 478: true, 480: true,
	}

	var rejected []int
	for idx, f := range frames {
		if _, err := opusSamples(f); err != nil {
			rejected = append(rejected, idx)
		}
	}

	// Exact agreement in both directions.
	got := map[int]bool{}
	for _, idx := range rejected {
		got[idx] = true
	}
	for idx := range libopusRejects {
		if !got[idx] {
			t.Errorf("frame %d is corrupted per libopus but passed validation", idx)
		}
	}
	for idx := range got {
		if !libopusRejects[idx] {
			t.Errorf("frame %d passed libopus but was rejected by the validator", idx)
		}
	}
	t.Logf("rejected %d of %d frames, matching libopus exactly", len(rejected), len(frames))
	// Guard the count so a future loosening of the rules is visible.
	if len(rejected) != 24 {
		t.Errorf("rejected %d frames, expected 24", len(rejected))
	}
	// Silence/DTX packets must never be rejected: 3 of them are TOC-only.
	for _, idx := range []int{455, 481, 507} {
		if got[idx] {
			t.Errorf("frame %d is a legal TOC-only DTX packet but was rejected", idx)
		}
	}
}

// The spool must never contain a packet that fails this check, so write() is
// where the guard goes. Verify the counter and that bad frames are dropped
// without disturbing the frames after them.
func TestSpoolWriterDropsInvalidFrames(t *testing.T) {
	dir := t.TempDir()
	w, err := newSpoolWriter(dir + "/t.opus")
	if err != nil {
		t.Fatal(err)
	}

	good := append([]byte{0x78}, make([]byte, 40)...)
	bad := make([]byte, 50)
	for i := range bad {
		bad[i] = 0x32
	}

	if err := w.write(good, 1, time.Now()); err != nil {
		t.Fatalf("good frame rejected: %v", err)
	}
	if err := w.write(bad, 2, time.Now()); err != nil {
		t.Fatalf("write returned an error for a dropped frame: %v", err)
	}
	if err := w.write(good, 3, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}

	frames, _, _, _ := w.stats()
	if frames != 2 {
		t.Fatalf("spool holds %d frames, want 2 (the corrupt one must be dropped)", frames)
	}
	if w.dropped != 1 {
		t.Fatalf("dropped counter = %d, want 1", w.dropped)
	}
	// and the surviving bytes must be the two good frames, not garbage
	raw, err := os.ReadFile(dir + "/t.opus")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2*(4+len(good)) {
		t.Fatalf("spool is %d bytes, want %d", len(raw), 2*(4+len(good)))
	}
}
