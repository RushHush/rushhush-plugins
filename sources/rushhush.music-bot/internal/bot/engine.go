// Package bot implements the music bot command parser, multi-channel queue manager,
// and loopback RTP playback lifecycle.
package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/audio"
	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/loopback"
	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/security"
)

const (
	// DefaultSourceUserID is the default virtual member ID registered on the SFU.
	DefaultSourceUserID = "bot:music"
	// DefaultMaxSessions caps concurrent active voice channels managed by the bot.
	DefaultMaxSessions = 8
	// DefaultMaxQueueLen caps queued tracks per channel.
	DefaultMaxQueueLen = 100
)

// LoopMode controls what happens when the current track reaches EOF.
type LoopMode string

const (
	LoopOff LoopMode = "off"
	LoopOne LoopMode = "one"
	LoopAll LoopMode = "all"
)

// ParseLoopMode parses "off", "one", or "all".
func ParseLoopMode(raw string) (LoopMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off":
		return LoopOff, nil
	case "one":
		return LoopOne, nil
	case "all":
		return LoopAll, nil
	default:
		return "", fmt.Errorf("invalid loop mode %q (expected off, one, or all)", raw)
	}
}

// TrackKind identifies whether a queued track comes from HTTP(S) or a local file.
type TrackKind string

const (
	TrackURL   TrackKind = "url"
	TrackLocal TrackKind = "local"
)

// Track represents a validated queued audio item.
type Track struct {
	ID          uint64    `json:"id"`
	Kind        TrackKind `json:"kind"`
	Source      string    `json:"source"`
	Title       string    `json:"title"`
	RequestedBy string    `json:"requestedBy,omitempty"`
}

// PlaybackState describes a channel's current playback state.
type PlaybackState string

const (
	StateStopped PlaybackState = "stopped"
	StatePlaying PlaybackState = "playing"
	StatePaused  PlaybackState = "paused"
)

// QueueSnapshot is a read-only view of a channel's queue and playback state.
type QueueSnapshot struct {
	ChannelID string        `json:"channelId"`
	State     PlaybackState `json:"state"`
	LoopMode  LoopMode      `json:"loopMode"`
	Current   *Track        `json:"current,omitempty"`
	Queue     []Track       `json:"queue"`
	SessionID string        `json:"sessionId,omitempty"`
}

// Event reports asynchronous playback lifecycle events (track started, error, detached, etc.).
type Event struct {
	ChannelID string `json:"channelId"`
	Kind      string `json:"kind"`
	Message   string `json:"message"`
}

// SourceOpener opens a validated track as an Opus FrameSource.
type SourceOpener func(ctx context.Context, track Track) (audio.FrameSource, error)

// BridgeClient abstracts *loopback.Client for clean dependency injection in tests.
type BridgeClient interface {
	Attach(ctx context.Context, channelID, sourceUserID string) (*loopback.Session, error)
}

// Config configures the music bot engine.
type Config struct {
	Bridge            BridgeClient
	HTTPClient        *security.SafeHTTPClient
	SourceUserID      string
	MaxSessions       int
	MaxQueueLen       int
	MaxFileBytes      int64
	AllowedLocalDirs  []string
	FFmpegPath        string
	HeartbeatInterval time.Duration
	// SourceOpener overrides default audio opening (primarily for unit tests).
	SourceOpener SourceOpener
	// DisablePacing skips real-time frame sleeping (useful for deterministic fast tests).
	DisablePacing bool
	// OnEvent receives asynchronous lifecycle notifications (must not block).
	OnEvent func(Event)
}

// Engine manages per-channel music queues and loopback audio sessions.
type Engine struct {
	cfg      Config
	opener   SourceOpener
	baseCtx  context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	closed   bool
	nextID   uint64
	channels map[string]*channelState
	wg       sync.WaitGroup
}

type channelState struct {
	channelID string
	state     PlaybackState
	loopMode  LoopMode
	current   *Track
	queue     []Track

	session    *loopback.Session
	runCancel  context.CancelFunc
	skipCancel context.CancelFunc
	wakeCh     chan struct{} // closed and replaced on pause/resume/skip/stop
	running    bool
	stopping   bool
}

func (c *channelState) notifyLocked() {
	if c.wakeCh != nil {
		close(c.wakeCh)
	}
	c.wakeCh = make(chan struct{})
}

var (
	schemeRegex      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	windowsDrivePath = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// NewEngine creates a new music bot command and playback engine.
func NewEngine(cfg Config) (*Engine, error) {
	if cfg.Bridge == nil {
		return nil, errors.New("bot: Bridge client is required")
	}
	if cfg.SourceUserID == "" {
		cfg.SourceUserID = DefaultSourceUserID
	}
	if err := loopback.ValidateBotSourceID(cfg.SourceUserID); err != nil {
		return nil, err
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = DefaultMaxSessions
	}
	if cfg.MaxQueueLen <= 0 {
		cfg.MaxQueueLen = DefaultMaxQueueLen
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = security.DefaultMaxDownloadBytes
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = loopback.DefaultHeartbeatInterval
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = security.NewSafeHTTPClient(security.SafeClientConfig{
			MaxBytes: cfg.MaxFileBytes,
		})
	}

	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{
		cfg:      cfg,
		baseCtx:  ctx,
		cancel:   cancel,
		channels: make(map[string]*channelState),
	}
	if cfg.SourceOpener != nil {
		e.opener = cfg.SourceOpener
	} else {
		e.opener = e.defaultOpenTrack
	}
	return e, nil
}

func (e *Engine) emit(channelID, kind, msg string) {
	if e.cfg.OnEvent != nil {
		e.cfg.OnEvent(Event{ChannelID: channelID, Kind: kind, Message: msg})
	}
}

func (e *Engine) defaultOpenTrack(ctx context.Context, track Track) (audio.FrameSource, error) {
	opts := audio.OpenOptions{
		FFmpegPath: e.cfg.FFmpegPath,
		MaxBytes:   e.cfg.MaxFileBytes,
	}
	switch track.Kind {
	case TrackURL:
		rc, _, _, err := e.cfg.HTTPClient.Open(ctx, track.Source)
		if err != nil {
			return nil, err
		}
		return audio.OpenStream(ctx, rc, track.Title, opts)
	case TrackLocal:
		resolved, _, err := security.ValidateLocalPath(track.Source, e.cfg.AllowedLocalDirs, e.cfg.MaxFileBytes)
		if err != nil {
			return nil, err
		}
		return audio.OpenLocalFile(ctx, resolved, opts)
	default:
		return nil, fmt.Errorf("bot: unknown track kind %q", track.Kind)
	}
}

func isURLInput(raw string) bool {
	if windowsDrivePath.MatchString(raw) {
		return false
	}
	return schemeRegex.MatchString(raw)
}

func (e *Engine) validateSource(raw string) (TrackKind, string, string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && ((raw[0] == '"' && raw[len(raw)-1] == '"') || (raw[0] == '\'' && raw[len(raw)-1] == '\'')) {
		raw = strings.TrimSpace(raw[1 : len(raw)-1])
	}
	if raw == "" {
		return "", "", "", errors.New("missing URL or local file path")
	}

	if isURLInput(raw) {
		u, err := security.ValidateURL(raw)
		if err != nil {
			return "", "", "", err
		}
		title := filepath.Base(u.Path)
		if title == "" || title == "." || title == "/" {
			title = u.Host
		}
		return TrackURL, u.String(), title, nil
	}

	resolved, _, err := security.ValidateLocalPath(raw, e.cfg.AllowedLocalDirs, e.cfg.MaxFileBytes)
	if err != nil {
		return "", "", "", err
	}
	return TrackLocal, resolved, filepath.Base(resolved), nil
}

// HandleCommand parses and executes a slash command for channelID.
// Supported commands: /play, /skip, /pause, /resume, /queue, /stop, /loop [off|one|all].
func (e *Engine) HandleCommand(ctx context.Context, channelID, sender, rawText string) (string, error) {
	if err := loopback.ValidateChannelID(channelID); err != nil {
		return "", err
	}
	text := strings.TrimSpace(rawText)
	if !strings.HasPrefix(text, "/") {
		return "", fmt.Errorf("commands must start with '/'")
	}

	cmd := text
	arg := ""
	if idx := strings.IndexAny(text, " \t"); idx >= 0 {
		cmd = text[:idx]
		arg = strings.TrimSpace(text[idx+1:])
	}
	cmd = strings.ToLower(cmd)

	switch cmd {
	case "/play":
		return e.cmdPlay(ctx, channelID, sender, arg)
	case "/skip":
		return e.cmdSkip(channelID)
	case "/pause":
		return e.cmdPause(channelID)
	case "/resume":
		return e.cmdResume(channelID)
	case "/queue":
		return e.cmdQueue(channelID)
	case "/stop":
		return e.cmdStop(ctx, channelID)
	case "/loop":
		return e.cmdLoop(channelID, arg)
	default:
		return "", fmt.Errorf("unknown command %q (supported: /play, /skip, /pause, /resume, /queue, /stop, /loop)", cmd)
	}
}

func (e *Engine) getOrCreateChannelLocked(channelID string) *channelState {
	ch, ok := e.channels[channelID]
	if !ok {
		ch = &channelState{
			channelID: channelID,
			state:     StateStopped,
			loopMode:  LoopOff,
			wakeCh:    make(chan struct{}),
		}
		e.channels[channelID] = ch
	}
	return ch
}

func (e *Engine) activeSessionCountLocked() int {
	n := 0
	for _, ch := range e.channels {
		if ch.running || ch.session != nil {
			n++
		}
	}
	return n
}

func (e *Engine) cmdPlay(ctx context.Context, channelID, sender, arg string) (string, error) {
	kind, source, title, err := e.validateSource(arg)
	if err != nil {
		return "", err
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return "", errors.New("music bot is shutting down")
	}

	ch := e.getOrCreateChannelLocked(channelID)
	if len(ch.queue) >= e.cfg.MaxQueueLen {
		e.mu.Unlock()
		return "", fmt.Errorf("queue is full (max %d tracks)", e.cfg.MaxQueueLen)
	}

	needStart := !ch.running
	if needStart && e.activeSessionCountLocked() >= e.cfg.MaxSessions {
		e.mu.Unlock()
		return "", fmt.Errorf("max concurrent music sessions reached (%d)", e.cfg.MaxSessions)
	}

	e.nextID++
	track := Track{
		ID:          e.nextID,
		Kind:        kind,
		Source:      source,
		Title:       title,
		RequestedBy: sender,
	}
	ch.queue = append(ch.queue, track)
	pos := len(ch.queue)

	if needStart {
		runCtx, runCancel := context.WithCancel(e.baseCtx)
		ch.runCancel = runCancel
		ch.running = true
		ch.stopping = false
		ch.state = StatePlaying
		ch.notifyLocked()
		e.wg.Add(1)
		go e.runChannel(runCtx, ch)
		e.mu.Unlock()
		return fmt.Sprintf("Playing: %s", track.Title), nil
	}
	e.mu.Unlock()
	_ = ctx
	return fmt.Sprintf("Queued (#%d): %s", pos, track.Title), nil
}

func (e *Engine) cmdSkip(channelID string) (string, error) {
	e.mu.Lock()
	ch := e.channels[channelID]
	if ch == nil || !ch.running || ch.current == nil {
		e.mu.Unlock()
		return "Nothing is currently playing.", nil
	}
	skipped := ch.current.Title
	if ch.skipCancel != nil {
		ch.skipCancel()
	}
	if ch.state == StatePaused {
		ch.state = StatePlaying
	}
	ch.notifyLocked()
	e.mu.Unlock()
	return fmt.Sprintf("Skipped: %s", skipped), nil
}

func (e *Engine) cmdPause(channelID string) (string, error) {
	e.mu.Lock()
	ch := e.channels[channelID]
	if ch == nil || !ch.running {
		e.mu.Unlock()
		return "Nothing is currently playing.", nil
	}
	if ch.state == StatePaused {
		e.mu.Unlock()
		return "Playback is already paused.", nil
	}
	ch.state = StatePaused
	ch.notifyLocked()
	e.mu.Unlock()
	return "Playback paused.", nil
}

func (e *Engine) cmdResume(channelID string) (string, error) {
	e.mu.Lock()
	ch := e.channels[channelID]
	if ch == nil || !ch.running {
		e.mu.Unlock()
		return "Nothing is currently playing.", nil
	}
	if ch.state != StatePaused {
		e.mu.Unlock()
		return "Playback is already running.", nil
	}
	ch.state = StatePlaying
	ch.notifyLocked()
	e.mu.Unlock()
	return "Playback resumed.", nil
}

func (e *Engine) cmdLoop(channelID, arg string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ch := e.getOrCreateChannelLocked(channelID)
	if strings.TrimSpace(arg) == "" {
		return fmt.Sprintf("Loop mode: %s", ch.loopMode), nil
	}
	mode, err := ParseLoopMode(arg)
	if err != nil {
		return "", err
	}
	ch.loopMode = mode
	return fmt.Sprintf("Loop mode set to %s.", mode), nil
}

func (e *Engine) cmdQueue(channelID string) (string, error) {
	snap := e.Snapshot(channelID)
	var b strings.Builder
	fmt.Fprintf(&b, "State: %s | Loop: %s", snap.State, snap.LoopMode)
	if snap.Current != nil {
		fmt.Fprintf(&b, "\nNow playing: %s", snap.Current.Title)
	}
	if len(snap.Queue) == 0 {
		if snap.Current == nil {
			b.WriteString("\nQueue is empty.")
		} else {
			b.WriteString("\nUp next: (empty)")
		}
		return b.String(), nil
	}
	b.WriteString("\nUp next:")
	for i, t := range snap.Queue {
		fmt.Fprintf(&b, "\n%d. %s", i+1, t.Title)
	}
	return b.String(), nil
}

func (e *Engine) cmdStop(ctx context.Context, channelID string) (string, error) {
	e.mu.Lock()
	ch := e.channels[channelID]
	if ch == nil || (!ch.running && ch.session == nil && len(ch.queue) == 0 && ch.current == nil) {
		e.mu.Unlock()
		return "Playback is already stopped.", nil
	}
	ch.queue = nil
	ch.current = nil
	ch.state = StateStopped
	ch.stopping = true
	if ch.skipCancel != nil {
		ch.skipCancel()
	}
	if ch.runCancel != nil {
		ch.runCancel()
	}
	ch.notifyLocked()
	e.mu.Unlock()

	e.waitChannelStopped(ctx, channelID)
	return "Stopped playback and cleared queue.", nil
}

func (e *Engine) waitChannelStopped(ctx context.Context, channelID string) {
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		e.mu.Lock()
		ch := e.channels[channelID]
		done := ch == nil || (!ch.running && ch.session == nil)
		e.mu.Unlock()
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Snapshot returns a copy of the channel's current queue/playback state.
func (e *Engine) Snapshot(channelID string) QueueSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	ch := e.channels[channelID]
	if ch == nil {
		return QueueSnapshot{
			ChannelID: channelID,
			State:     StateStopped,
			LoopMode:  LoopOff,
			Queue:     []Track{},
		}
	}
	snap := QueueSnapshot{
		ChannelID: channelID,
		State:     ch.state,
		LoopMode:  ch.loopMode,
		Queue:     make([]Track, len(ch.queue)),
	}
	copy(snap.Queue, ch.queue)
	if ch.current != nil {
		cp := *ch.current
		snap.Current = &cp
	}
	if ch.session != nil {
		snap.SessionID = ch.session.ID()
	}
	return snap
}

// ActiveSessions returns the number of channels currently running or attached.
func (e *Engine) ActiveSessions() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.activeSessionCountLocked()
}

// Close cancels all playback loops and cleanly detaches every active loopback session.
func (e *Engine) Close(ctx context.Context) {
	e.mu.Lock()
	e.closed = true
	for _, ch := range e.channels {
		ch.stopping = true
		ch.state = StateStopped
		ch.queue = nil
		ch.current = nil
		if ch.skipCancel != nil {
			ch.skipCancel()
		}
		if ch.runCancel != nil {
			ch.runCancel()
		}
		ch.notifyLocked()
	}
	e.mu.Unlock()
	e.cancel()

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}

	e.mu.Lock()
	var leftovers []*loopback.Session
	for _, ch := range e.channels {
		if ch.session != nil {
			leftovers = append(leftovers, ch.session)
			ch.session = nil
		}
	}
	e.mu.Unlock()
	for _, s := range leftovers {
		_ = s.Detach(ctx)
	}
}

func (e *Engine) runChannel(runCtx context.Context, ch *channelState) {
	defer e.wg.Done()

	var sess *loopback.Session
	defer func() {
		if sess != nil {
			detachCtx, cancel := context.WithTimeout(context.Background(), loopback.DefaultHTTPTimeout)
			_ = sess.Detach(detachCtx)
			cancel()
			e.emit(ch.channelID, "detached", fmt.Sprintf("detached session %s", sess.ID()))
		}
		e.mu.Lock()
		ch.session = nil
		ch.current = nil
		ch.state = StateStopped
		ch.running = false
		ch.stopping = false
		ch.runCancel = nil
		ch.skipCancel = nil
		ch.notifyLocked()
		e.mu.Unlock()
	}()

	attachCtx, attachCancel := context.WithTimeout(runCtx, loopback.DefaultHTTPTimeout)
	attached, err := e.cfg.Bridge.Attach(attachCtx, ch.channelID, e.cfg.SourceUserID)
	attachCancel()
	if err != nil {
		e.emit(ch.channelID, "error", fmt.Sprintf("attach loopback session failed: %v", err))
		e.mu.Lock()
		ch.queue = nil
		e.mu.Unlock()
		return
	}
	sess = attached
	sess.StartHeartbeatLoop(runCtx, e.cfg.HeartbeatInterval)

	e.mu.Lock()
	if ch.stopping || runCtx.Err() != nil {
		e.mu.Unlock()
		return
	}
	ch.session = sess
	e.mu.Unlock()
	e.emit(ch.channelID, "attached", fmt.Sprintf("attached session %s", sess.ID()))

	var repeatTrack *Track
	for {
		if runCtx.Err() != nil {
			return
		}

		e.mu.Lock()
		if ch.stopping {
			e.mu.Unlock()
			return
		}
		var next Track
		if repeatTrack != nil {
			next = *repeatTrack
			repeatTrack = nil
		} else if len(ch.queue) > 0 {
			next = ch.queue[0]
			ch.queue = ch.queue[1:]
		} else {
			e.mu.Unlock()
			return
		}

		trackCtx, trackCancel := context.WithCancel(runCtx)
		ch.current = &next
		ch.skipCancel = trackCancel
		if ch.state != StatePaused {
			ch.state = StatePlaying
		}
		e.mu.Unlock()

		e.emit(ch.channelID, "track_start", next.Title)
		completed, playErr := e.playSingleTrack(trackCtx, ch, sess, next)
		trackCancel()

		e.mu.Lock()
		ch.skipCancel = nil
		mode := ch.loopMode
		stopping := ch.stopping
		e.mu.Unlock()

		if playErr != nil && !errors.Is(playErr, context.Canceled) {
			e.emit(ch.channelID, "error", fmt.Sprintf("playback error for %s: %v", next.Title, playErr))
		}
		if stopping || runCtx.Err() != nil {
			return
		}

		if completed {
			switch mode {
			case LoopOne:
				cp := next
				repeatTrack = &cp
			case LoopAll:
				e.mu.Lock()
				if len(ch.queue) < e.cfg.MaxQueueLen {
					ch.queue = append(ch.queue, next)
				}
				e.mu.Unlock()
			}
		}
	}
}

func (e *Engine) playSingleTrack(trackCtx context.Context, ch *channelState, sess *loopback.Session, track Track) (completed bool, err error) {
	src, err := e.opener(trackCtx, track)
	if err != nil {
		return false, err
	}
	var closeOnce sync.Once
	closeSrc := func() {
		closeOnce.Do(func() { _ = src.Close() })
	}
	stopCancel := context.AfterFunc(trackCtx, closeSrc)
	defer func() {
		stopCancel()
		closeSrc()
	}()

	firstFrame := true
	var nextDeadline time.Time
	for {
		if !e.waitWhilePaused(trackCtx, ch, &nextDeadline) {
			return false, context.Canceled
		}

		frame, err := src.NextFrame()
		if trackCtx.Err() != nil {
			return false, context.Canceled
		}
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}

		if !e.cfg.DisablePacing {
			now := time.Now()
			if nextDeadline.IsZero() {
				nextDeadline = now
			}
			if wait := time.Until(nextDeadline); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-trackCtx.Done():
					timer.Stop()
					return false, context.Canceled
				case <-timer.C:
				}
			}
			step := frame.Duration
			if step <= 0 {
				step = audio.SamplesToDuration(frame.Samples)
			}
			nextDeadline = nextDeadline.Add(step)
			if nextDeadline.Before(time.Now().Add(-100 * time.Millisecond)) {
				nextDeadline = time.Now()
			}
		}

		if !e.waitWhilePaused(trackCtx, ch, &nextDeadline) {
			return false, context.Canceled
		}

		if err := sess.SendOpusFrame(frame.Data, frame.Samples, firstFrame); err != nil {
			return false, err
		}
		firstFrame = false
	}
}

func (e *Engine) waitWhilePaused(ctx context.Context, ch *channelState, nextDeadline *time.Time) bool {
	paused := false
	for {
		e.mu.Lock()
		state := ch.state
		stopping := ch.stopping
		wakeCh := ch.wakeCh
		e.mu.Unlock()

		if stopping || ctx.Err() != nil {
			return false
		}
		if state != StatePaused {
			if paused {
				*nextDeadline = time.Time{}
			}
			return true
		}
		paused = true
		select {
		case <-ctx.Done():
			return false
		case <-wakeCh:
		}
	}
}
