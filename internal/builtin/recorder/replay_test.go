package recorder

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// End-to-end: replay the real field capture through the spool writer, then
// confirm that every byte written is a packet libopus can decode. This is the
// property that matters — not just "the guard runs", but "the archive decodes".
func TestSpoolReplayOfRealCaptureIsFullyDecodable(t *testing.T) {
	src := "/home/sam/.hermes/cache/scratch/reccap/tracks/685115072426803238.opus"
	data, err := os.ReadFile(src)
	if err != nil {
		t.Skipf("capture not present: %v", err)
	}

	dir := t.TempDir()
	w, err := newSpoolWriter(filepath.Join(dir, "out.opus"))
	if err != nil {
		t.Fatal(err)
	}

	var in int
	t0 := time.Now()
	for i := 0; i+4 <= len(data); {
		n := int(uint32(data[i]) | uint32(data[i+1])<<8 | uint32(data[i+2])<<16 | uint32(data[i+3])<<24)
		i += 4
		if n == 0 || i+n > len(data) {
			t.Fatalf("source framing broken at %d", i)
		}
		frame := data[i : i+n]
		i += n
		in++
		if err := w.write(frame, uint16(in), t0.Add(time.Duration(in)*20*time.Millisecond)); err != nil {
			t.Fatalf("write %d: %v", in, err)
		}
	}
	dropped := w.droppedFrames()
	if err := w.close(); err != nil {
		t.Fatal(err)
	}

	written, _, _, _ := w.stats()
	t.Logf("in=%d written=%d dropped=%d", in, written, dropped)
	if dropped != 24 {
		t.Errorf("dropped %d frames, expected the 24 that libopus rejects", dropped)
	}
	if written != in-24 {
		t.Errorf("wrote %d frames, want %d", written, in-24)
	}

	// Re-parse what landed on disk and validate every packet again.
	out, err := os.ReadFile(filepath.Join(dir, "out.opus"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	pos := 0
	for pos+4 <= len(out) {
		n := int(uint32(out[pos]) | uint32(out[pos+1])<<8 | uint32(out[pos+2])<<16 | uint32(out[pos+3])<<24)
		pos += 4
		if n == 0 || pos+n > len(out) {
			t.Fatalf("output framing broken at %d", pos)
		}
		if _, err := opusSamples(out[pos : pos+n]); err != nil {
			t.Fatalf("a packet that failed validation reached the spool: %v", err)
		}
		pos += n
		count++
	}
	if count != written {
		t.Errorf("re-parsed %d frames, wrote %d", count, written)
	}
	if len(out) != pos {
		t.Errorf("trailing bytes in spool: %d of %d", len(out)-pos, len(out))
	}
}
