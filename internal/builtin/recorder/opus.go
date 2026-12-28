package recorder

import "fmt"

// Opus packet validation.
//
// Discord hands us Opus packets that have already been decrypted, and the
// recorder stores them verbatim. A malformed packet must never reach the spool:
// a decoder reading it produces garbage or stalls, and the archive is the ONLY
// copy of the meeting, so there is nothing to fall back on.
//
// Observed in the field (2026-12-27 capture): 9 of 517 frames arrived as a
// single repeated byte (50 x 0x32). The length prefix and the record framing
// were intact, so the damage happened before the spool and cannot be found by
// inspecting record boundaries. It IS detectable by parsing the packet: TOC
// 0x32 declares code 2, which needs a length byte followed by two frames. The
// length byte says 50 but only 48 bytes remain, so the packet is structurally
// impossible.
//
// This implements the framing rules of RFC 6716 section 3.2. It deliberately
// does not decode: parsing is cheap enough to run on every packet from every
// speaker in realtime, whereas decoding would need a stateful decoder per
// speaker. A packet that passes here may still be acoustically useless; the
// goal is only to keep provably-broken bytes out of the archive.

// opusFrameSamples maps an Opus TOC config (RFC 6716 Table 2) to a frame
// duration in samples at 48 kHz. Every config is 2.5-60 ms.
var opusFrameSamples = [32]int{
	480, 960, 1920, 2880, //  0-3   SILK NB   10/20/40/60
	480, 960, 1920, 2880, //  4-7   SILK MB   10/20/40/60
	480, 960, 1920, 2880, //  8-11  SILK WB   10/20/40/60
	480, 960, //             12-13 Hybrid SWB 10/20
	480, 960, //             14-15 Hybrid FB  10/20
	120, 240, 480, 960, //   16-19 CELT NB    2.5/5/10/20
	120, 240, 480, 960, //   20-23 CELT WB    2.5/5/10/20
	120, 240, 480, 960, //   24-27 CELT SWB   2.5/5/10/20
	120, 240, 480, 960, //   28-31 CELT FB    2.5/5/10/20
}

// maxOpusPacket is the largest legal packet: 120 ms of stereo at 510 kbit/s.
const maxOpusPacket = 1275 * 3

// opusSamples validates one Opus packet and reports its duration in samples at
// 48 kHz. The error explains which framing rule the packet violated.
func opusSamples(pkt []byte) (int, error) {
	if len(pkt) == 0 {
		return 0, fmt.Errorf("empty packet")
	}
	if len(pkt) > maxOpusPacket {
		return 0, fmt.Errorf("packet too large: %d bytes", len(pkt))
	}

	toc := pkt[0]
	per := opusFrameSamples[int(toc>>3)]
	body := pkt[1:]

	switch int(toc & 0x03) {
	case 0: // one frame fills the packet
		// A TOC-only packet (no payload) is legal: it is the DTX form, "this
		// frame is silence / nothing changed", and libopus decodes it as normal
		// silence. Rejecting it would create gaps across every quiet stretch.
		// The field capture contains three of these (frames 455, 481, 507).
		return per, nil

	case 1: // two equal-sized frames
		if len(body) == 0 || len(body)%2 != 0 {
			return 0, fmt.Errorf("code 1 needs an even payload, got %d", len(body))
		}
		return 2 * per, nil

	case 2: // two frames, explicit size for the first
		n1, used, ok := opusFrameLen(body)
		if !ok {
			return 0, fmt.Errorf("code 2 has no length field")
		}
		rest := len(body) - used
		if n1 > rest {
			// This is the check that catches the repeated-byte corruption.
			return 0, fmt.Errorf("code 2 frame 1 declares %d bytes but only %d remain", n1, rest)
		}
		if rest-n1 == 0 {
			return 0, fmt.Errorf("code 2 frame 2 is empty")
		}
		return 2 * per, nil

	default: // code 3: arbitrary frame count, optional padding
		samples, err := opusCode3Samples(body, per)
		if err != nil {
			return 0, err
		}
		return samples, nil
	}
}

// opusCode3Samples handles code 3: a frame-count byte, an optional padding
// length, one length field per frame except the last, then the frames.
func opusCode3Samples(body []byte, per int) (int, error) {
	if len(body) == 0 {
		return 0, fmt.Errorf("code 3 carries no frame count")
	}
	ch := body[0]
	frames := int(ch & 0x3F)
	if frames == 0 || frames > 48 {
		return 0, fmt.Errorf("code 3 frame count %d out of range", frames)
	}

	pos := 1
	padLen := 0
	if ch&0x40 != 0 { // VBR: padding length present
		n, used, ok := opusFrameLen(body[1:])
		if !ok {
			return 0, fmt.Errorf("code 3 padding length truncated")
		}
		padLen = n
		pos = 1 + used
	}
	if pos > len(body) {
		return 0, fmt.Errorf("code 3 header truncated")
	}

	payload := body[pos:]
	if padLen > len(payload) {
		return 0, fmt.Errorf("code 3 padding %d exceeds payload %d", padLen, len(payload))
	}
	payload = payload[:len(payload)-padLen]

	// One length per frame, except the last frame which takes the remainder.
	lens := make([]int, 0, frames-1)
	p := 0
	for f := 0; f < frames-1; f++ {
		n, used, ok := opusFrameLen(payload[p:])
		if !ok {
			return 0, fmt.Errorf("code 3 length field for frame %d truncated", f)
		}
		lens = append(lens, n)
		p += used
	}

	rest := len(payload) - p
	if rest <= 0 {
		return 0, fmt.Errorf("code 3 has no frame data")
	}
	for f, n := range lens {
		if n > rest {
			return 0, fmt.Errorf("code 3 frame %d declares %d bytes but only %d remain", f, n, rest)
		}
		rest -= n
	}
	if rest == 0 {
		return 0, fmt.Errorf("code 3 last frame is empty")
	}
	return frames * per, nil
}

// opusFrameLen reads a frame length using the 1- or 2-byte encoding from RFC
// 6716: a byte of 255 continues, any smaller byte terminates.
func opusFrameLen(b []byte) (n int, used int, ok bool) {
	if len(b) == 0 {
		return 0, 0, false
	}
	if b[0] < 255 {
		return int(b[0]), 1, true
	}
	if len(b) < 2 {
		return 0, 0, false
	}
	return 254 + int(b[1]), 2, true
}
