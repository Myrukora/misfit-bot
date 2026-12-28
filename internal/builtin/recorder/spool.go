package recorder

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// spoolWriter appends length-prefixed Opus frames for ONE speaker to one file.
//
// Framing matches disgo's voice.NewOpusWriter / voice.NewOpusReader: a 4-byte
// little-endian uint32 length followed by the frame. That means the resulting
// file can be fed straight to voice.NewOpusReader, and any external decoder
// only needs to strip the prefix.
//
// One file per speaker is the whole point: Discord delivers voice as per-SSRC
// Opus streams, so nobody is ever mixed together. That removes any need for a
// diarization model downstream and makes interruptions non-destructive.
type spoolWriter struct {
	mu       sync.Mutex
	f        *os.File
	buf      []byte
	frames   int
	bytes    int
	dropped  int
	firstSeq uint16
	lastSeq  uint16
	started  time.Time
	ended    time.Time
	// t0 is this track's offset in seconds from the meeting start, taken from
	// the first packet's local arrival time. Per-SSRC RTP timestamps have
	// independent bases and MUST NOT be compared across speakers.
	t0 time.Duration
}

func newSpoolWriter(path string) (*spoolWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create spool dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open spool file: %w", err)
	}
	return &spoolWriter{f: f, buf: make([]byte, 4)}, nil
}

// write appends one frame. arrived is the local receipt time, not an RTP time.
//
// A packet that fails Opus framing validation is dropped and counted instead of
// being written: storing a recognisably broken packet would corrupt the only
// copy of the meeting, and a decoder later has no way to recover. Dropping the
// frame loses at most the 2.5-60 ms it covered, which is far cheaper.
func (w *spoolWriter) write(frame []byte, seq uint16, arrived time.Time) error {
	if len(frame) == 0 {
		return nil
	}
	if _, err := opusSamples(frame); err != nil {
		w.mu.Lock()
		w.dropped++
		w.mu.Unlock()
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.frames == 0 {
		w.started = arrived
		w.firstSeq = seq
	} else if !seqAfter(seq, w.lastSeq) {
		// A frame that is not newer than the previous one is a reorder or a
		// duplicate. Dropping it keeps the opus stream decodable; a decoder
		// that sees time go backwards produces a click, not speech.
		return nil
	}
	w.lastSeq = seq
	w.ended = arrived

	binary.LittleEndian.PutUint32(w.buf, uint32(len(frame)))
	if _, err := w.f.Write(w.buf); err != nil {
		return fmt.Errorf("write frame length: %w", err)
	}
	if _, err := w.f.Write(frame); err != nil {
		return fmt.Errorf("write frame: %w", err)
	}
	w.frames++
	w.bytes += len(frame)
	return nil
}

// seqAfter reports whether seq is newer than prev, tolerating 16-bit
// wraparound. The delta is interpreted as a signed 16-bit value, which is the
// standard RTP sequence comparison: anything in (0, 32767] is newer, anything
// in (0, 32768] going backwards is stale. Comparing the raw magnitudes instead
// makes 65535 after 0 look "newer", which resurrects a stale packet.
func seqAfter(seq, prev uint16) bool {
	d := int16(seq - prev)
	return d > 0
}

func (w *spoolWriter) stats() (frames, bytes int, duration time.Duration, offset time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.frames, w.bytes, w.ended.Sub(w.started), w.t0
}

// droppedFrames reports how many malformed packets were refused.
func (w *spoolWriter) droppedFrames() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dropped
}

func (w *spoolWriter) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Sync()
	if cerr := w.f.Close(); err == nil {
		err = cerr
	}
	w.f = nil
	return err
}

// speakerTrack is everything the recorder knows about one participant.
type speakerTrack struct {
	UserID snowflake.ID
	Tag    string
	File   string
	Spool  *spoolWriter
}
