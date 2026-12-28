package recorder

// testOpusFrame builds a structurally valid Opus packet: TOC 0x78 is config 15
// (CELT fullband, 20 ms) with code 0, so the payload is one frame that fills the
// rest of the packet. Tests that need the spool to accept a frame must use this
// rather than arbitrary bytes, because the spool now refuses anything that
// fails Opus framing validation.
func testOpusFrame(n int) []byte {
	if n < 1 {
		n = 1
	}
	pkt := make([]byte, n)
	pkt[0] = 0x78
	return pkt
}
