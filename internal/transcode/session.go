package transcode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// chunkSize is a whole number of 188-byte MPEG-TS packets, so every
	// chunk, and so the backlog a late viewer starts with, begins on a
	// packet boundary.
	chunkSize = 188 * 64
	// backlogChunks is how much recent output a viewer joining a running
	// session receives first: about 1.5 MB, a few seconds of video and
	// enough to include a keyframe at the encoder's 2-second GOP. Media
	// servers probe a stream before playing it, and the probe needs data
	// straight away.
	backlogChunks = 128
	// viewerBuffer is how many chunks a viewer may fall behind before it is
	// dropped, so one stalled connection never holds up the others.
	viewerBuffer = backlogChunks + 256
)

// ErrNoOutput is returned when ffmpeg produced nothing within the start
// timeout, usually because the source is down or never answered.
var ErrNoOutput = errors.New("transcode: the source produced no video in time")

// errTooSlow ends a viewer whose connection cannot keep up.
var errTooSlow = errors.New("transcode: viewer fell too far behind")

// session is one ffmpeg process for one channel, fanned out to every
// connection watching it. Media servers open several connections to the
// same channel (a probe, a buffer, their own ffmpeg), and they must all
// share one encode.
type session struct {
	t       *Transcoder
	key     string
	target  Target
	started time.Time
	cancel  context.CancelFunc
	bytes   atomic.Int64

	mu      sync.Mutex
	viewers map[*viewer]struct{}
	backlog [][]byte
	idle    *time.Timer
	idled   bool
	done    bool
}

// viewer is one connection's queue of chunks. err is set before ch is
// closed.
type viewer struct {
	ch  chan []byte
	err error
}

func newSession(t *Transcoder, key string, target Target) *session {
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{t: t, key: key, target: target, started: time.Now(), cancel: cancel, viewers: map[*viewer]struct{}{}}
	go s.run(ctx)
	return s
}

// join adds a viewer, primed with the recent backlog. It returns nil if
// the session has already ended.
func (s *session) join() *viewer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return nil
	}
	v := &viewer{ch: make(chan []byte, viewerBuffer)}
	for _, c := range s.backlog {
		v.ch <- c
	}
	s.viewers[v] = struct{}{}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	return v
}

// leave removes a viewer. The last one to leave starts the idle grace
// period, after which ffmpeg stops unless someone else joins.
func (s *session) leave(v *viewer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.viewers[v]; !ok {
		return
	}
	delete(s.viewers, v)
	s.startIdleLocked()
}

func (s *session) startIdleLocked() {
	if len(s.viewers) > 0 || s.done || s.idle != nil {
		return
	}
	s.idle = time.AfterFunc(s.t.idleGrace, func() {
		s.mu.Lock()
		stop := len(s.viewers) == 0 && !s.done
		s.idled = stop
		s.mu.Unlock()
		if stop {
			s.cancel()
		}
	})
}

// broadcast hands a chunk to every viewer without ever blocking: a viewer
// whose queue is full is dropped.
func (s *session) broadcast(chunk []byte) {
	s.bytes.Add(int64(len(chunk)))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.backlog = append(s.backlog, chunk)
	if len(s.backlog) > backlogChunks {
		s.backlog = s.backlog[len(s.backlog)-backlogChunks:]
	}
	for v := range s.viewers {
		select {
		case v.ch <- chunk:
		default:
			v.err = errTooSlow
			close(v.ch)
			delete(s.viewers, v)
		}
	}
	s.startIdleLocked()
}

// finish ends every viewer with err (nil when the session ended normally)
// and frees the session's slot.
func (s *session) finish(err error) {
	s.mu.Lock()
	s.done = true
	for v := range s.viewers {
		v.err = err
		close(v.ch)
	}
	s.viewers = nil
	s.backlog = nil
	if s.idle != nil {
		s.idle.Stop()
	}
	s.mu.Unlock()
	s.t.remove(s)
}

// info describes the session for status displays.
func (s *session) info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionInfo{Channel: s.key, Name: s.target.Name, Viewers: len(s.viewers), Since: s.started, Bytes: s.bytes.Load()}
}

func (s *session) run(ctx context.Context) {
	log := s.t.logger.With("channel", s.key, "name", s.target.Name)
	cmd := exec.CommandContext(ctx, s.t.ffmpeg, s.t.Args(s.target)...)
	// Don't let a stuck pipe keep a killed ffmpeg's slot.
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		s.finish(err)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		s.finish(err)
		return
	}
	if err := cmd.Start(); err != nil {
		s.finish(fmt.Errorf("transcode: start ffmpeg: %w", err))
		return
	}
	log.Info("transcode started", "url", s.target.URL, "hw", s.t.hw)
	tailCh := make(chan []string, 1)
	go func() { tailCh <- logStderr(stderr, log) }()

	var gotData, timedOut atomic.Bool
	startTimer := time.AfterFunc(s.t.startTimeout, func() {
		if !gotData.Load() {
			timedOut.Store(true)
			s.cancel()
		}
	})
	for {
		buf := make([]byte, chunkSize)
		n, err := io.ReadFull(stdout, buf)
		if n > 0 {
			gotData.Store(true)
			s.broadcast(buf[:n])
		}
		if err != nil {
			break
		}
	}
	startTimer.Stop()
	// Read stderr to the end before Wait closes the pipe, so the last
	// lines (the reason for a failure) are not lost. A process that will
	// not exit is killed by the canceled context.
	var tail []string
	select {
	case tail = <-tailCh:
	case <-time.After(cmd.WaitDelay):
		s.cancel()
		tail = <-tailCh
	}
	waitErr := cmd.Wait()
	s.cancel()

	s.mu.Lock()
	idled := s.idled
	s.mu.Unlock()
	var result error
	switch {
	case timedOut.Load():
		result = ErrNoOutput
	case idled:
		// The last viewer left; that is the normal way a live stream ends.
	case waitErr != nil:
		result = fmt.Errorf("transcode: ffmpeg: %w", waitErr)
		if len(tail) > 0 {
			result = fmt.Errorf("%w: %s", result, tail[len(tail)-1])
		}
	}
	took := time.Since(s.started).Round(time.Second)
	if result != nil {
		attrs := []any{"url", s.target.URL, "hw", s.t.hw, "took", took, "bytes", s.bytes.Load(), "err", result}
		if len(tail) > 0 {
			attrs = append(attrs, "ffmpeg", strings.Join(tail, " | "))
		}
		log.Error("transcode failed", attrs...)
	} else {
		log.Info("transcode stopped", "took", took, "bytes", s.bytes.Load())
	}
	s.finish(result)
}
