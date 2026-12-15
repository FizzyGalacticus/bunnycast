package transcode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	// lastPTS is the latest timestamp sent, in 90 kHz ticks, so a restarted
	// ffmpeg can continue from it.
	lastPTS atomic.Int64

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

// Restart policy for a running stream that stalls or drops out.
const (
	// maxRestarts is how many restarts in a row are tried before the
	// session fails.
	maxRestarts = 3
	// healthyRun is how long a run must last for the next interruption
	// to count as a fresh problem rather than another restart in a row.
	healthyRun = time.Minute
)

// errStalled ends a run whose ffmpeg stopped producing output.
var errStalled = errors.New("transcode: the stream stalled")

// errSourceEnded ends a run whose ffmpeg exited cleanly mid-stream.
var errSourceEnded = errors.New("transcode: the source ended")

// run keeps ffmpeg running for the session's life. A stream that stalls or
// drops out after it has started is restarted, its timestamps continuing
// from where it stopped, so viewers stay connected and players see one
// continuous stream; a stream that never starts fails at once.
func (s *session) run(ctx context.Context) {
	log := s.t.logger.With("channel", s.key, "name", s.target.Name)
	log.Info("transcode started", "url", s.target.URL, "hw", s.t.hw)

	var (
		started  bool
		failures int
		offset   time.Duration
	)
	for {
		r := s.runOnce(ctx, log, offset)
		started = started || r.gotData
		took := time.Since(s.started).Round(time.Second)
		if ctx.Err() != nil {
			// The last viewer left; that is the normal way a live stream ends.
			log.Info("transcode stopped", "took", took, "bytes", s.bytes.Load())
			s.finish(nil)
			return
		}
		reason := r.reason()
		if r.ranFor >= healthyRun {
			failures = 0
		}
		failures++
		if !started || failures > maxRestarts {
			if started {
				reason = fmt.Errorf("%w (gave up after %d restarts)", reason, maxRestarts)
			}
			s.fail(log, reason, took, r.tail)
			return
		}
		attrs := []any{"err", reason, "attempt", failures}
		if len(r.tail) > 0 {
			attrs = append(attrs, "ffmpeg", strings.Join(r.tail, " | "))
		}
		log.Warn("transcode interrupted, restarting", attrs...)
		if pts := s.lastPTS.Load(); pts > 0 {
			offset = time.Duration(pts) * time.Second / ptsHz
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(failures) * s.t.restartDelay):
		}
	}
}

func (s *session) fail(log *slog.Logger, err error, took time.Duration, tail []string) {
	attrs := []any{"url", s.target.URL, "hw", s.t.hw, "took", took, "bytes", s.bytes.Load(), "err", err}
	if len(tail) > 0 {
		attrs = append(attrs, "ffmpeg", strings.Join(tail, " | "))
	}
	log.Error("transcode failed", attrs...)
	s.finish(err)
}

// runResult is how one ffmpeg run ended.
type runResult struct {
	gotData  bool
	timedOut bool
	stalled  bool
	startErr error
	waitErr  error
	tail     []string
	ranFor   time.Duration
}

func (r runResult) reason() error {
	switch {
	case r.startErr != nil:
		return r.startErr
	case r.timedOut:
		return ErrNoOutput
	case r.stalled:
		return errStalled
	case r.waitErr != nil:
		err := fmt.Errorf("transcode: ffmpeg: %w", r.waitErr)
		if len(r.tail) > 0 {
			err = fmt.Errorf("%w: %s", err, r.tail[len(r.tail)-1])
		}
		return err
	default:
		return errSourceEnded
	}
}

// runOnce runs one ffmpeg until it exits, produces nothing in time, or
// stalls. offset shifts its timestamps to continue an earlier run's.
func (s *session) runOnce(ctx context.Context, log *slog.Logger, offset time.Duration) runResult {
	began := time.Now()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, s.t.ffmpeg, s.t.args(s.target, offset)...)
	// Don't let a stuck pipe keep a killed ffmpeg's slot.
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return runResult{startErr: err}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return runResult{startErr: err}
	}
	if err := cmd.Start(); err != nil {
		return runResult{startErr: fmt.Errorf("transcode: start ffmpeg: %w", err)}
	}
	tailCh := make(chan []string, 1)
	go func() { tailCh <- logStderr(stderr, log) }()

	// The watchdog ends a run that produces nothing: at first within the
	// start timeout, later within the stall timeout. Live HLS delivers a
	// segment every few seconds, so a long silence means ffmpeg is stuck.
	var gotData, timedOut, stalled atomic.Bool
	var lastOutput atomic.Int64
	lastOutput.Store(began.UnixNano())
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(max(min(s.t.startTimeout, s.t.stallTimeout)/4, 10*time.Millisecond))
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			quiet := time.Since(time.Unix(0, lastOutput.Load()))
			switch {
			case !gotData.Load() && quiet >= s.t.startTimeout:
				timedOut.Store(true)
				cancel()
				return
			case gotData.Load() && quiet >= s.t.stallTimeout:
				stalled.Store(true)
				cancel()
				return
			}
		}
	}()

	for {
		buf := make([]byte, chunkSize)
		n, err := io.ReadFull(stdout, buf)
		if n > 0 {
			gotData.Store(true)
			lastOutput.Store(time.Now().UnixNano())
			if pts := maxPTS(buf[:n]); pts > s.lastPTS.Load() {
				s.lastPTS.Store(pts)
			}
			s.broadcast(buf[:n])
		}
		if err != nil {
			break
		}
	}
	// Read stderr to the end before Wait closes the pipe, so the last
	// lines (the reason for a failure) are not lost. A process that will
	// not exit is killed by the canceled context.
	var tail []string
	select {
	case tail = <-tailCh:
	case <-time.After(cmd.WaitDelay):
		cancel()
		tail = <-tailCh
	}
	waitErr := cmd.Wait()
	return runResult{
		gotData:  gotData.Load(),
		timedOut: timedOut.Load(),
		stalled:  stalled.Load(),
		waitErr:  waitErr,
		tail:     tail,
		ranFor:   time.Since(began),
	}
}
