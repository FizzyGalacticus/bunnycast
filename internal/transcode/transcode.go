// Package transcode re-encodes live streams on demand with ffmpeg, so a
// media server on weak hardware receives H.264/AAC in MPEG-TS that it only
// needs to remux. Hardware encoding uses VA-API when configured.
package transcode

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
)

// Hardware acceleration modes.
const (
	HWNone  = "none"
	HWVAAPI = "vaapi"
)

// ErrBusy is returned when the concurrent transcode limit is reached.
var ErrBusy = errors.New("transcode: all slots in use")

// ErrUnavailable is returned when ffmpeg is not installed.
var ErrUnavailable = errors.New("transcode: ffmpeg not found")

// Target is the stream to transcode.
type Target struct {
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

// WithMaxSessions bounds concurrent transcodes.
func WithMaxSessions(n int) Option {
	return func(t *Transcoder) { t.slots = make(chan struct{}, max(n, 1)) }
}

// WithLogger sets the logger; ffmpeg's warnings are logged through it.
func WithLogger(l *slog.Logger) Option {
	return func(t *Transcoder) { t.logger = l }
}

// Transcoder runs ffmpeg per viewer.
type Transcoder struct {
	ffmpeg    string
	hw        string
	device    string
	maxHeight int
	videoKbps int
	slots     chan struct{}
	logger    *slog.Logger
	active    atomic.Int32
	available bool
}

// New returns a Transcoder. It is usable only if ffmpeg is found.
func New(opts ...Option) *Transcoder {
	t := &Transcoder{
		ffmpeg:    "ffmpeg",
		hw:        HWNone,
		device:    "/dev/dri/renderD128",
		maxHeight: 1080,
		videoKbps: 4000,
		slots:     make(chan struct{}, 2),
		logger:    slog.New(slog.DiscardHandler),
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
	Available   bool   `json:"available"`
	HW          string `json:"hw"`
	Active      int    `json:"active"`
	MaxSessions int    `json:"maxSessions"`
}

// Info reports availability and load.
func (t *Transcoder) Info() Info {
	return Info{Available: t.available, HW: t.hw, Active: int(t.active.Load()), MaxSessions: cap(t.slots)}
}

// Available reports whether ffmpeg was found.
func (t *Transcoder) Available() bool {
	return t.available
}

// Stream transcodes target into w as MPEG-TS until the source ends, w
// fails or ctx is canceled (the viewer left).
func (t *Transcoder) Stream(ctx context.Context, w io.Writer, target Target) error {
	if !t.available {
		return ErrUnavailable
	}
	select {
	case t.slots <- struct{}{}:
	default:
		return ErrBusy
	}
	defer func() { <-t.slots }()
	t.active.Add(1)
	defer t.active.Add(-1)

	cmd := exec.CommandContext(ctx, t.ffmpeg, t.Args(target)...)
	cmd.Stdout = w
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			// The viewer left before ffmpeg started.
			return nil
		}
		return fmt.Errorf("transcode: start ffmpeg: %w", err)
	}
	t.logger.Info("transcode started", "url", target.URL, "hw", t.hw)
	t.logStderr(stderr)
	err = cmd.Wait()
	t.logger.Info("transcode stopped", "url", target.URL)
	if ctx.Err() != nil {
		// The viewer disconnected; that is the normal way a live stream ends.
		return nil
	}
	return err
}

func (t *Transcoder) logStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			t.logger.Warn("ffmpeg", "msg", line)
		}
	}
	if err := sc.Err(); err != nil {
		t.logger.Debug("ffmpeg log ended", "err", err)
	}
}

// Args builds the ffmpeg command line for target.
func (t *Transcoder) Args(target Target) []string {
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
	return append(args,
		// A keyframe every two seconds lets players join quickly.
		"-g", "60", "-keyint_min", "60",
		"-c:a", "aac", "-b:a", "160k", "-ac", "2", "-ar", "48000",
		// Send packets as soon as they are muxed so players start quickly.
		"-flush_packets", "1",
		"-f", "mpegts", "-mpegts_flags", "+resend_headers", "pipe:1",
	)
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
