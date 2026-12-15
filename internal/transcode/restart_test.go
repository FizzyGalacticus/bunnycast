package transcode

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tsChunk builds one chunk of MPEG-TS packets whose first packet starts a
// video PES packet with the given PTS.
func tsChunk(pts int64) []byte {
	chunk := make([]byte, chunkSize)
	for off := 0; off < len(chunk); off += tsPacketSize {
		pkt := chunk[off : off+tsPacketSize]
		pkt[0], pkt[1], pkt[2], pkt[3] = 0x47, 0x01, 0x00, 0x10 // PID 0x100, payload only
	}
	pkt := chunk[:tsPacketSize]
	pkt[1] |= 0x40 // payload unit start
	pes := pkt[4:]
	copy(pes, []byte{0, 0, 1, 0xE0, 0, 0, 0x80, 0x80, 5})
	pes[9] = byte(0x21 | (pts>>29)&0x0E)
	pes[10] = byte(pts >> 22)
	pes[11] = byte((pts>>14)&0xFE | 1)
	pes[12] = byte(pts >> 7)
	pes[13] = byte((pts<<1)&0xFE | 1)
	return chunk
}

func TestMaxPTS(t *testing.T) {
	assert.Equal(t, int64(900000), maxPTS(tsChunk(900000)))
	big := int64(1)<<32 + 12345
	assert.Equal(t, big, maxPTS(tsChunk(big)), "all 33 bits")
	assert.Equal(t, int64(-1), maxPTS(make([]byte, chunkSize)), "no sync bytes")

	two := append(tsChunk(100), tsChunk(5000)...)
	assert.Equal(t, int64(5000), maxPTS(two))
}

func TestArgsReadTimeoutAndOffset(t *testing.T) {
	tr := New()
	plain := strings.Join(tr.Args(Target{URL: "http://up/x.m3u8"}), " ")
	assert.Contains(t, plain, "-rw_timeout 10000000 -i http://up/x.m3u8")
	assert.NotContains(t, plain, "-output_ts_offset")

	shifted := strings.Join(tr.args(Target{URL: "http://up/x.m3u8"}, 12500*time.Millisecond), " ")
	assert.Contains(t, shifted, "-output_ts_offset 12.500")
}

// TestStalledStreamRestarts runs a fake ffmpeg that sends one chunk and
// then hangs; the next one streams normally. The viewer must stay
// connected throughout and the second ffmpeg must continue the first's
// timestamps.
func TestStalledStreamRestarts(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.ts")
	require.NoError(t, os.WriteFile(first, tsChunk(10*ptsHz), 0o644))
	argsLog := filepath.Join(dir, "args")
	script := `n=$(wc -l < ` + argsLog + ` 2>/dev/null || echo 0)
echo "$@" >> ` + argsLog + `
if [ "$n" -eq 0 ]; then cat ` + first + `; exec sleep 60; fi
while :; do head -c 12032 /dev/zero; sleep 0.01; done
`
	var logs syncBuffer
	tr := New(
		WithFFmpeg(fakeFFmpeg(t, script)),
		WithStallTimeout(300*time.Millisecond),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
	)
	tr.restartDelay = time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	out := &syncWriter{}
	done := make(chan error, 1)
	go func() { done <- tr.Stream(ctx, out, "a", Target{URL: "http://up/a.m3u8"}) }()

	require.Eventually(t, func() bool { return out.Len() > 10*chunkSize }, 5*time.Second, 10*time.Millisecond,
		"data flows again after the stall")
	cancel()
	require.NoError(t, <-done)

	raw, err := os.ReadFile(argsLog)
	require.NoError(t, err)
	runs := strings.Split(strings.TrimSpace(string(raw)), "\n")
	require.Len(t, runs, 2)
	assert.NotContains(t, runs[0], "-output_ts_offset")
	assert.Contains(t, runs[1], "-output_ts_offset 10.000", "timestamps continue from the first run")
	assert.Contains(t, logs.String(), `level=WARN msg="transcode interrupted, restarting"`)
	assert.Contains(t, logs.String(), "the stream stalled")
}

func TestRestartsGiveUp(t *testing.T) {
	starts := filepath.Join(t.TempDir(), "starts")
	tr := New(WithFFmpeg(fakeFFmpeg(t, "echo started >> "+starts+"\nhead -c 12032 /dev/zero; echo 'Connection reset' >&2; exit 1\n")))
	tr.restartDelay = time.Millisecond

	err := tr.Stream(context.Background(), &bytes.Buffer{}, "a", Target{URL: "http://up/a"})
	require.ErrorContains(t, err, "gave up after 3 restarts")
	require.ErrorContains(t, err, "Connection reset")
	assert.Equal(t, 1+maxRestarts, countStarts(t, starts))
	assert.Equal(t, 0, tr.Info().Active, "the slot is freed")
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
