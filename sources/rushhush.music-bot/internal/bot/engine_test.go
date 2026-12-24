package bot

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/audio"
	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/loopback"
	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/security"
)

type testLoopbackBridge struct {
	token      string
	httpLn     net.Listener
	httpSrv    *http.Server
	udpConn    *net.UDPConn
	mu         sync.Mutex
	sessions   map[string]*testSession
	detached   []string
	attachCnt  int
	heartbeats int
	frames     []capturedFrame
	frameCh    chan capturedFrame
}

type testSession struct {
	idHex     string
	idRaw     [loopback.SessionIDBytes]byte
	tokenRaw  [loopback.SessionTokenBytes]byte
	channelID string
}

type capturedFrame struct {
	sessionID string
	magic     string
	version   byte
	flags     byte
	rtpPT     byte
	rtpMarker bool
	rtpSeq    uint16
	rtpTS     uint32
	rtpSSRC   uint32
	payload   []byte
}

func startTestBridge(t *testing.T) *testLoopbackBridge {
	t.Helper()
	var tokRaw [32]byte
	_, _ = rand.Read(tokRaw[:])
	token := hex.EncodeToString(tokRaw[:])

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ua, _ := net.ResolveUDPAddr("udp4", "127.0.0.1:0")
	uc, err := net.ListenUDP("udp4", ua)
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}

	b := &testLoopbackBridge{
		token:    token,
		httpLn:   ln,
		udpConn:  uc,
		sessions: make(map[string]*testSession),
		frameCh:  make(chan capturedFrame, 512),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChannelID    string `json:"channelId"`
			SourceUserID string `json:"sourceUserId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var sid [loopback.SessionIDBytes]byte
		var tok [loopback.SessionTokenBytes]byte
		_, _ = rand.Read(sid[:])
		_, _ = rand.Read(tok[:])
		ts := &testSession{
			idHex:     hex.EncodeToString(sid[:]),
			idRaw:     sid,
			tokenRaw:  tok,
			channelID: req.ChannelID,
		}
		b.mu.Lock()
		b.sessions[ts.idHex] = ts
		b.attachCnt++
		b.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessionId":      ts.idHex,
			"sessionToken":   hex.EncodeToString(tok[:]),
			"channelId":      req.ChannelID,
			"sourceUserId":   req.SourceUserID,
			"mediaAddr":      b.udpConn.LocalAddr().String(),
			"headerMagic":    loopback.Magic,
			"headerVersion":  loopback.Version,
			"headerBytes":    loopback.HeaderBytes,
			"maxPacketBytes": loopback.DefaultMaxPacketBytes,
			"ttlMs":          30000,
		})
	})
	mux.HandleFunc("POST /v1/sessions/{id}/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		b.mu.Lock()
		if _, ok := b.sessions[id]; !ok {
			b.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "session_not_found"})
			return
		}
		b.heartbeats++
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"sessionId": id, "expiresInMs": 30000})
	})
	mux.HandleFunc("DELETE /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		b.mu.Lock()
		if _, ok := b.sessions[id]; !ok {
			b.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "session_not_found"})
			return
		}
		delete(b.sessions, id)
		b.detached = append(b.detached, id)
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"detached": true, "sessionId": id})
	})

	b.httpSrv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+b.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})}
	go func() { _ = b.httpSrv.Serve(ln) }()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, _, err := uc.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < loopback.HeaderBytes+loopback.MinRTPHeaderBytes {
				continue
			}
			sidHex := hex.EncodeToString(buf[6:22])
			b.mu.Lock()
			sess := b.sessions[sidHex]
			valid := sess != nil && bytes.Equal(buf[22:54], sess.tokenRaw[:])
			if valid {
				payload := make([]byte, n-(loopback.HeaderBytes+loopback.MinRTPHeaderBytes))
				copy(payload, buf[loopback.HeaderBytes+loopback.MinRTPHeaderBytes:n])
				cf := capturedFrame{
					sessionID: sidHex,
					magic:     string(buf[0:4]),
					version:   buf[4],
					flags:     buf[5],
					rtpPT:     buf[55] & 0x7f,
					rtpMarker: buf[55]&0x80 != 0,
					rtpSeq:    binary.BigEndian.Uint16(buf[56:58]),
					rtpTS:     binary.BigEndian.Uint32(buf[58:62]),
					rtpSSRC:   binary.BigEndian.Uint32(buf[62:66]),
					payload:   payload,
				}
				b.frames = append(b.frames, cf)
				select {
				case b.frameCh <- cf:
				default:
				}
			}
			b.mu.Unlock()
		}
	}()

	t.Cleanup(func() {
		_ = b.httpSrv.Close()
		_ = b.udpConn.Close()
	})
	return b
}

func (b *testLoopbackBridge) url() string { return "http://" + b.httpLn.Addr().String() }

func (b *testLoopbackBridge) activeCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.sessions)
}

func (b *testLoopbackBridge) detachedCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.detached)
}

func (b *testLoopbackBridge) heartbeatCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heartbeats
}

func (b *testLoopbackBridge) frameCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.frames)
}

func writeTestOggFile(t *testing.T, dir, name string, frames [][]byte) string {
	t.Helper()
	data, err := audio.EncodeOggOpus(2, 312, frames)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func waitUntil(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", msg)
}

func TestEngineEndToEndLoopbackPlaybackAndDetach(t *testing.T) {
	mb := startTestBridge(t)
	client, err := loopback.NewClient(mb.url(), mb.token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	dir := t.TempDir()
	track1 := writeTestOggFile(t, dir, "one.opus", [][]byte{
		{0xfc, 0x01, 0x01},
		{0xfc, 0x01, 0x02},
	})
	track2 := writeTestOggFile(t, dir, "two.opus", [][]byte{
		{0xfc, 0x02, 0x01},
	})

	eng, err := NewEngine(Config{
		Bridge:           client,
		AllowedLocalDirs: []string{dir},
		DisablePacing:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close(context.Background())

	ctx := context.Background()
	if _, err := eng.HandleCommand(ctx, "voice-1", "alice", "/play "+track1); err != nil {
		t.Fatalf("/play 1: %v", err)
	}
	if _, err := eng.HandleCommand(ctx, "voice-1", "alice", "/play "+track2); err != nil {
		t.Fatalf("/play 2: %v", err)
	}

	waitUntil(t, func() bool { return mb.frameCount() == 3 && mb.detachedCount() == 1 }, "3 frames forwarded and clean detach on EOF")

	mb.mu.Lock()
	frames := append([]capturedFrame(nil), mb.frames...)
	mb.mu.Unlock()
	for i, f := range frames {
		if f.magic != "RHLP" || f.version != 1 || f.flags != 0 {
			t.Fatalf("frame %d invalid RHLP header: %+v", i, f)
		}
		if f.rtpPT != 111 {
			t.Fatalf("frame %d PT = %d, want 111", i, f.rtpPT)
		}
		if i > 0 {
			if f.rtpSeq != frames[i-1].rtpSeq+1 {
				t.Fatalf("frame %d seq discontinuity: %d -> %d", i, frames[i-1].rtpSeq, f.rtpSeq)
			}
			if f.rtpTS != frames[i-1].rtpTS+960 {
				t.Fatalf("frame %d ts discontinuity: %d -> %d", i, frames[i-1].rtpTS, f.rtpTS)
			}
		}
	}
	if mb.activeCount() != 0 {
		t.Fatalf("expected 0 active sessions after queue EOF, got %d", mb.activeCount())
	}
}

type blockingSource struct {
	mu      sync.Mutex
	sent    int
	release chan struct{}
	closed  bool
}

func (b *blockingSource) NextFrame() (audio.Frame, error) {
	b.mu.Lock()
	b.sent++
	n := b.sent
	b.mu.Unlock()
	if n > 1 {
		<-b.release
		return audio.Frame{}, io.EOF
	}
	return audio.Frame{
		Data:     []byte{0xfc, 0xaa, byte(n)},
		Samples:  960,
		Duration: 20 * time.Millisecond,
	}, nil
}

func (b *blockingSource) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		close(b.release)
	}
	return nil
}

func TestEngineCommandsPauseResumeSkipLoopStopAndLimits(t *testing.T) {
	mb := startTestBridge(t)
	client, err := loopback.NewClient(mb.url(), mb.token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	dir := t.TempDir()
	f1 := writeTestOggFile(t, dir, "a.opus", [][]byte{{0xfc, 0x0a}})
	f2 := writeTestOggFile(t, dir, "b.opus", [][]byte{{0xfc, 0x0b}})

	var mu sync.Mutex
	var openLog []string
	eng, err := NewEngine(Config{
		Bridge:            client,
		AllowedLocalDirs:  []string{dir},
		MaxSessions:       1,
		HeartbeatInterval: 50 * time.Millisecond,
		DisablePacing:     true,
		SourceOpener: func(ctx context.Context, track Track) (audio.FrameSource, error) {
			mu.Lock()
			openLog = append(openLog, track.Title)
			count := len(openLog)
			mu.Unlock()
			if track.Title == "a.opus" && count == 1 {
				return &blockingSource{release: make(chan struct{})}, nil
			}
			// Keep subsequent tracks open until canceled/skipped so we can test /queue, /pause, /loop, /stop.
			if track.Title == "a.opus" || track.Title == "b.opus" {
				return &channelControlledSource{ctx: ctx, frame: []byte{0xfc, 0xbb}}, nil
			}
			return nil, errors.New("unexpected track")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close(context.Background())

	ctx := context.Background()

	// SSRF blocked immediately before attaching any session.
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/play http://127.0.0.1:8080/x.opus"); !errors.Is(err, security.ErrBlockedAddress) {
		t.Fatalf("expected SSRF block on loopback URL, got %v", err)
	}
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/play http://169.254.169.254/latest/meta-data"); !errors.Is(err, security.ErrBlockedAddress) {
		t.Fatalf("expected SSRF block on metadata IP, got %v", err)
	}
	if mb.activeCount() != 0 {
		t.Fatalf("SSRF-blocked /play must not attach a session")
	}

	// Start playback on ch-1, queue second track.
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/play "+f1); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return mb.activeCount() == 1 && mb.frameCount() >= 1 }, "ch-1 attached and streaming")

	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/play "+f2); err != nil {
		t.Fatal(err)
	}

	// MaxSessions=1 blocks a second channel.
	if _, err := eng.HandleCommand(ctx, "ch-2", "bob", "/play "+f1); err == nil {
		t.Fatal("expected max sessions error for ch-2")
	}

	// /queue reflects current + queued track.
	qReply, err := eng.HandleCommand(ctx, "ch-1", "alice", "/queue")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains([]byte(qReply), []byte("a.opus")) || !bytes.Contains([]byte(qReply), []byte("b.opus")) {
		t.Fatalf("unexpected /queue output: %s", qReply)
	}

	// /pause halts emission while heartbeats keep session alive.
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/pause"); err != nil {
		t.Fatal(err)
	}
	snap := eng.Snapshot("ch-1")
	if snap.State != StatePaused {
		t.Fatalf("expected paused state, got %s", snap.State)
	}
	time.Sleep(150 * time.Millisecond)
	if mb.heartbeatCount() < 1 {
		t.Fatalf("expected heartbeats while paused, got %d", mb.heartbeatCount())
	}

	// /resume restores playing state.
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/resume"); err != nil {
		t.Fatal(err)
	}
	if got := eng.Snapshot("ch-1").State; got != StatePlaying {
		t.Fatalf("expected playing state after resume, got %s", got)
	}

	// /loop validation and modes.
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/loop bogus"); err == nil {
		t.Fatal("expected error for invalid loop mode")
	}
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/loop one"); err != nil {
		t.Fatal(err)
	}
	if eng.Snapshot("ch-1").LoopMode != LoopOne {
		t.Fatal("expected LoopOne")
	}

	// /skip advances to b.opus.
	skipReply, err := eng.HandleCommand(ctx, "ch-1", "alice", "/skip")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains([]byte(skipReply), []byte("a.opus")) {
		t.Fatalf("unexpected /skip reply: %s", skipReply)
	}
	waitUntil(t, func() bool {
		s := eng.Snapshot("ch-1")
		return s.Current != nil && s.Current.Title == "b.opus"
	}, "skip to b.opus")

	// /stop clears queue and cleanly detaches session.
	if _, err := eng.HandleCommand(ctx, "ch-1", "alice", "/stop"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return mb.activeCount() == 0 && mb.detachedCount() == 1 }, "clean detach after /stop")
	finalSnap := eng.Snapshot("ch-1")
	if finalSnap.State != StateStopped || len(finalSnap.Queue) != 0 || finalSnap.Current != nil {
		t.Fatalf("unexpected snapshot after /stop: %+v", finalSnap)
	}
}

type channelControlledSource struct {
	ctx   context.Context
	frame []byte
	once  bool
}

func (s *channelControlledSource) NextFrame() (audio.Frame, error) {
	if !s.once {
		s.once = true
		return audio.Frame{Data: s.frame, Samples: 960, Duration: 20 * time.Millisecond}, nil
	}
	<-s.ctx.Done()
	return audio.Frame{}, s.ctx.Err()
}

func (s *channelControlledSource) Close() error { return nil }

func TestIsURLInputHandlesWindowsPaths(t *testing.T) {
	if isURLInput(`C:\music\song.opus`) {
		t.Fatal("Windows backslash drive path must not be treated as URL")
	}
	if isURLInput(`D:/music/song.opus`) {
		t.Fatal("Windows slash drive path must not be treated as URL")
	}
	if !isURLInput(`https://example.com/song.opus`) {
		t.Fatal("https URL must be treated as URL")
	}
	if !isURLInput(`file:///etc/passwd`) {
		t.Fatal("file: URI must be treated as URL so SSRF guard rejects it")
	}
}

func TestEngineLoopOneAndLoopAll(t *testing.T) {
	mb := startTestBridge(t)
	client, err := loopback.NewClient(mb.url(), mb.token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	dir := t.TempDir()
	f1 := writeTestOggFile(t, dir, "one.opus", [][]byte{{0xfc, 0x01}})
	f2 := writeTestOggFile(t, dir, "two.opus", [][]byte{{0xfc, 0x02}})

	var mu sync.Mutex
	var played []string
	var gateLoopAll bool
	var gateOnce sync.Once
	f1Started := make(chan struct{})
	releaseF1 := make(chan struct{})

	eng, err := NewEngine(Config{
		Bridge:           client,
		AllowedLocalDirs: []string{dir},
		DisablePacing:    true,
		SourceOpener: func(ctx context.Context, track Track) (audio.FrameSource, error) {
			mu.Lock()
			played = append(played, track.Title)
			shouldGate := gateLoopAll && track.Title == "one.opus"
			mu.Unlock()
			if shouldGate {
				var wait bool
				gateOnce.Do(func() {
					close(f1Started)
					wait = true
				})
				if wait {
					select {
					case <-releaseF1:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			}
			return audio.OpenLocalFile(ctx, track.Source, audio.OpenOptions{})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close(context.Background())

	ctx := context.Background()
	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/loop one"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/play "+f1); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(played) >= 3
	}, "loop one repeating one.opus")
	mu.Lock()
	loopOneSeq := append([]string(nil), played[:3]...)
	mu.Unlock()
	for i, title := range loopOneSeq {
		if title != "one.opus" {
			t.Fatalf("loop-one[%d] = %q, want one.opus (seq=%v)", i, title, loopOneSeq)
		}
	}
	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/stop"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	played = nil
	gateLoopAll = true
	mu.Unlock()

	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/loop all"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/play "+f1); err != nil {
		t.Fatal(err)
	}
	// Ensure one.opus is actively open before enqueueing two.opus so it cannot
	// hit EOF and re-queue ahead of two.opus under DisablePacing.
	select {
	case <-f1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first one.opus to start in loop-all")
	}
	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/play "+f2); err != nil {
		t.Fatal(err)
	}
	close(releaseF1)

	waitUntil(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(played) >= 4
	}, "loop all cycling one.opus and two.opus")
	mu.Lock()
	seq := append([]string(nil), played[:4]...)
	mu.Unlock()
	if seq[0] != "one.opus" || seq[1] != "two.opus" || seq[2] != "one.opus" || seq[3] != "two.opus" {
		t.Fatalf("unexpected loop-all sequence: %v", seq)
	}
	if _, err := eng.HandleCommand(ctx, "loop-ch", "alice", "/stop"); err != nil {
		t.Fatal(err)
	}
}
