// Package transcode re-encodes live streams on demand with ffmpeg, so a
// media server on weak hardware receives H.264/AAC in MPEG-TS that it only
// needs to remux. Hardware encoding uses VA-API when configured.
package transcode

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Hardware acceleration modes.
const (
	HWNone  = "none"
	HWVAAPI = "vaapi"
)

// ErrBusy is returned when the limit of channels transcoding at once is
// reached.
var ErrBusy = errors.New("transcode: all slots in use")

// ErrUnavailable is returned when ffmpeg is not installed.
var ErrUnavailable = errors.New("transcode: ffmpeg not found")

// Target is the stream to transcode.
type Target struct {
	// Name labels the channel in logs and status.
	Name      string
	URL       string
	Referrer  string
	UserAgent string
}

// Option configures a Transcoder.
type Option func(*Transcoder)

// WithFFmpeg sets the ffmpeg binary.
func WithFFmpeg(path string) Option {
	return func(t *Transcoder) { t.ffmpeg = path }
}

// WithHW selects hardware acceleration and, for VA-API, the render device.
func WithHW(mode, device string) Option {
	return func(t *Transcoder) { t.hw, t.device = mode, device }
}

// WithMaxHeight caps the output height; taller sources are scaled down.
func WithMaxHeight(h int) Option {
	return func(t *Transcoder) { t.maxHeight = h }
}

// WithVideoBitrate sets the target video bitrate in kbit/s.
func WithVideoBitrate(kbps int) Option {
	return func(t *Transcoder) { t.videoKbps = kbps }
}

// WithMaxSessions bounds how many channels transcode at once. Any number
// of viewers can share a channel's transcode.
func WithMaxSessions(n int) Option {
	return func(t *Transcoder) { t.maxSessions = max(n, 1) }
}

// WithRelaxedHLS turns off ffmpeg's check that HLS segment URLs end in a
// known media extension. Newer ffmpeg (7.1 and later) refuses segments
// such as ".../segment/280836958" that many ad-inserting servers use.
// Only enable it when SupportsRelaxedHLS says ffmpeg has the option: older
// builds reject it.
func WithRelaxedHLS(on bool) Option {
	return func(t *Transcoder) { t.relaxedHLS = on }
}

// SupportsRelaxedHLS reports whether the ffmpeg binary has the HLS
// extension_picky option.
func SupportsRelaxedHLS(ctx context.Context, ffmpeg string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-h", "demuxer=hls")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return err == nil && strings.Contains(string(out), "-extension_picky")
}

// WithStartTimeout sets how long ffmpeg may take to produce its first
// output before the session fails with ErrNoOutput.
func WithStartTimeout(d time.Duration) Option {
	return func(t *Transcoder) { t.startTimeout = d }
}

// WithStallTimeout sets how long a running stream may go without output
// before its ffmpeg is restarted.
func WithStallTimeout(d time.Duration) Option {
	return func(t *Transcoder) { t.stallTimeout = d }
}

// WithIdleGrace sets how long a session keeps running after its last
// viewer leaves. Media servers probe a stream, disconnect, and connect
// again to play it, and should find it still running.
func WithIdleGrace(d time.Duration) Option {
	return func(t *Transcoder) { t.idleGrace = d }
}

// WithLogger sets the logger; ffmpeg's warnings are logged through it.
func WithLogger(l *slog.Logger) Option {
	return func(t *Transcoder) { t.logger = l }
}

// Transcoder runs one ffmpeg per channel being watched, shared by all of
// that channel's viewers.
type Transcoder struct {
	ffmpeg       string
	hw           string
	device       string
	maxHeight    int
	videoKbps    int
	maxSessions  int
	startTimeout time.Duration
	idleGrace    time.Duration
	stallTimeout time.Duration
	restartDelay time.Duration
	relaxedHLS   bool
	logger       *slog.Logger
	available    bool

	mu       sync.Mutex
	sessions map[string]*session
}

// New returns a Transcoder. It is usable only if ffmpeg is found.
func New(opts ...Option) *Transcoder {
	t := &Transcoder{
		ffmpeg:       "ffmpeg",
		hw:           HWNone,
		device:       "/dev/dri/renderD128",
		maxHeight:    1080,
		videoKbps:    4000,
		maxSessions:  2,
		startTimeout: 20 * time.Second,
		idleGrace:    10 * time.Second,
		stallTimeout: 15 * time.Second,
		restartDelay: time.Second,
		logger:       slog.New(slog.DiscardHandler),
		sessions:     map[string]*session{},
	}
	for _, opt := range opts {
		opt(t)
	}
	if path, err := exec.LookPath(t.ffmpeg); err == nil {
		t.ffmpeg, t.available = path, true
	}
	return t
}

// Info describes the transcoder for status displays.
type Info struct {
	Available bool   `json:"available"`
	HW        string `json:"hw"`
	// Active is how many channels are transcoding.
	Active      int           `json:"active"`
	MaxSessions int           `json:"maxSessions"`
	Sessions    []SessionInfo `json:"sessions"`
}

// SessionInfo describes one channel's running transcode.
type SessionInfo struct {
	Channel string    `json:"channel"`
	Name    string    `json:"name"`
	Viewers int       `json:"viewers"`
	Since   time.Time `json:"since"`
	Bytes   int64     `json:"bytes"`
}

// Info reports availability and load.
func (t *Transcoder) Info() Info {
	t.mu.Lock()
	sessions := make([]*session, 0, len(t.sessions))
	for _, s := range t.sessions {
		sessions = append(sessions, s)
	}
	t.mu.Unlock()
	infos := make([]SessionInfo, len(sessions))
	for i, s := range sessions {
		infos[i] = s.info()
	}
	slices.SortFunc(infos, func(a, b SessionInfo) int { return strings.Compare(a.Channel, b.Channel) })
	return Info{Available: t.available, HW: t.hw, Active: len(infos), MaxSessions: t.maxSessions, Sessions: infos}
}

// Available reports whether ffmpeg was found.
func (t *Transcoder) Available() bool {
	return t.available
}

// Stream writes the channel key's transcoded MPEG-TS to w until the
// source ends, w fails or ctx is canceled (the viewer left, which returns
// nil). Viewers of the same key share one ffmpeg; a viewer joining a
// running session starts with its last few seconds of output.
func (t *Transcoder) Stream(ctx context.Context, w io.Writer, key string, target Target) error {
	if !t.available {
		return ErrUnavailable
	}
	s, v, err := t.join(key, target)
	if err != nil {
		return err
	}
	defer s.leave(v)
	for {
		select {
		case <-ctx.Done():
			return nil
		case chunk, ok := <-v.ch:
			if !ok {
				return v.err
			}
			if _, err := w.Write(chunk); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
}

// join attaches a viewer to key's session, starting one if there is a free
// slot.
func (t *Transcoder) join(key string, target Target) (*session, *viewer, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.sessions[key]; ok {
		if v := s.join(); v != nil {
			return s, v, nil
		}
		// It is ending; its slot is freed in a moment, so start afresh.
		delete(t.sessions, key)
	}
	if len(t.sessions) >= t.maxSessions {
		return nil, nil, ErrBusy
	}
	s := newSession(t, key, target)
	t.sessions[key] = s
	return s, s.join(), nil
}

// remove frees s's slot, unless key already belongs to a newer session.
func (t *Transcoder) remove(s *session) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions[s.key] == s {
		delete(t.sessions, s.key)
	}
}

// stderrTail is how many of ffmpeg's last messages a failure reports.
const stderrTail = 5

// logStderr logs each line ffmpeg writes and returns the last few, which
// explain a failure.
func logStderr(r io.Reader, log *slog.Logger) []string {
	var tail []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		log.Warn("ffmpeg", "msg", line)
		if len(tail) == stderrTail {
			tail = append(tail[:0], tail[1:]...)
		}
		tail = append(tail, line)
	}
	if err := sc.Err(); err != nil {
		log.Debug("ffmpeg log ended", "err", err)
	}
	return tail
}

// Args builds the ffmpeg command line for target.
func (t *Transcoder) Args(target Target) []string {
	return t.args(target, 0)
}

// args builds the command line, shifting output timestamps by offset when
// a restarted ffmpeg continues an earlier one's stream.
func (t *Transcoder) args(target Target, offset time.Duration) []string {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
	if t.hw == HWVAAPI {
		// Decode on the GPU where it can (falling back to software for
		// codecs it cannot), filter in system memory, upload to encode.
		args = append(args,
			"-init_hw_device", "vaapi=va:"+t.device,
			"-filter_hw_device", "va",
			"-hwaccel", "vaapi", "-hwaccel_device", "va",
		)
	}
	ua := target.UserAgent
	if ua == "" {
		ua = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"
	}
	args = append(args, "-user_agent", ua)
	if target.Referrer != "" {
		args = append(args, "-referer", target.Referrer)
	}
	args = append(args,
		"-fflags", "+genpts+discardcorrupt",
		"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_on_network_error", "1", "-reconnect_delay_max", "5",
		// Fail a read that hangs, rather than waiting forever, so the
		// reconnect logic (or, failing that, the stall watchdog) can act.
		"-rw_timeout", "10000000",
	)
	// HLS-only: ffmpeg rejects the option outright for any other input.
	if t.relaxedHLS && isHLS(target.URL) {
		args = append(args, "-extension_picky", "0")
	}
	args = append(args,
		"-i", target.URL,
		// No -map: ffmpeg's default picks the highest-resolution video and
		// the best audio, which for an HLS master playlist is its best
		// variant. Subtitles and data streams are dropped.
		"-sn", "-dn",
	)

	// Deinterlace only frames flagged as interlaced, then cap the height.
	scale := "scale=w=-2:h='min(ih," + strconv.Itoa(t.maxHeight) + ")'"
	kbps := strconv.Itoa(t.videoKbps)
	rate := []string{"-b:v", kbps + "k", "-maxrate", strconv.Itoa(t.videoKbps*3/2) + "k", "-bufsize", strconv.Itoa(t.videoKbps*2) + "k"}
	if t.hw == HWVAAPI {
		args = append(args, "-vf", "bwdif=deint=interlaced,"+scale+",format=nv12,hwupload", "-c:v", "h264_vaapi", "-profile:v", "high")
	} else {
		args = append(args, "-vf", "bwdif=deint=interlaced,"+scale+",format=yuv420p", "-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency")
	}
	args = append(args, rate...)
	if offset > 0 {
		args = append(args, "-output_ts_offset", strconv.FormatFloat(offset.Seconds(), 'f', 3, 64))
	}
	return append(args,
		// A keyframe every two seconds lets players join quickly.
		"-g", "60", "-keyint_min", "60",
		"-c:a", "aac", "-b:a", "160k", "-ac", "2", "-ar", "48000",
		// Send packets as soon as they are muxed so players start quickly.
		"-flush_packets", "1",
		"-f", "mpegts", "-mpegts_flags", "+resend_headers", "pipe:1",
	)
}

// isHLS reports whether u names an HLS playlist.
func isHLS(u string) bool {
	parsed, err := url.Parse(u)
	if err != nil {
		return false
	}
	p := strings.ToLower(parsed.Path)
	return strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u")
}

// Compatible reports whether probed HLS codecs are already H.264 and AAC,
// which media servers remux without re-encoding. Unknown codecs (never
// probed) count as compatible.
func Compatible(codecs string) bool {
	for c := range strings.SplitSeq(codecs, ",") {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if !strings.HasPrefix(c, "avc1") && !strings.HasPrefix(c, "avc3") && !strings.HasPrefix(c, "mp4a.40") {
			return false
		}
	}
	return true
}
