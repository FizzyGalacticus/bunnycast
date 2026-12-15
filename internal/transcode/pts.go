package transcode

// tsPacketSize is the size of an MPEG-TS packet.
const tsPacketSize = 188

// ptsHz is the MPEG-TS presentation clock rate.
const ptsHz = 90000

// maxPTS returns the highest presentation timestamp (in 90 kHz ticks)
// among the PES headers that start in chunk, which must begin on a packet
// boundary, or -1 if none does. Only packets that start a PES packet are
// examined, a few per frame, so this is cheap enough for every chunk.
func maxPTS(chunk []byte) int64 {
	best := int64(-1)
	for off := 0; off+tsPacketSize <= len(chunk); off += tsPacketSize {
		pkt := chunk[off : off+tsPacketSize]
		if pkt[0] != 0x47 || pkt[1]&0x40 == 0 {
			continue // not in sync, or no payload start
		}
		payload := 4
		switch (pkt[3] >> 4) & 0x3 {
		case 0x2:
			continue // adaptation field only
		case 0x3:
			payload += 1 + int(pkt[4])
		}
		if pts, ok := pesPTS(pkt[min(payload, tsPacketSize):]); ok && pts > best {
			best = pts
		}
	}
	return best
}

// pesPTS reads the PTS of a PES header, if it has one.
func pesPTS(p []byte) (int64, bool) {
	// start code, stream id, length, flags, flags, header length, PTS(5).
	// Only audio, video and private stream 1 headers carry the flags.
	if len(p) < 14 || p[0] != 0 || p[1] != 0 || p[2] != 1 || p[7]&0x80 == 0 {
		return 0, false
	}
	if id := p[3]; id != 0xBD && (id < 0xC0 || id > 0xEF) {
		return 0, false
	}
	pts := int64(p[9]>>1&0x07)<<30 |
		int64(p[10])<<22 |
		int64(p[11]>>1)<<15 |
		int64(p[12])<<7 |
		int64(p[13]>>1)
	return pts, true
}
