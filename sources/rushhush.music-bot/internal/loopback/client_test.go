package loopback

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockBridge struct {
	token    string
	httpLn   net.Listener
	httpSrv  *http.Server
	udpConn  *net.UDPConn
	mu       sync.Mutex
	sessions map[string]*mockSession
	detached []string
	frames   [][]byte
	frameCh  chan []byte
}

type mockSession struct {
	idHex        string
	idRaw        [SessionIDBytes]byte
	tokenHex     string
	tokenRaw     [SessionTokenBytes]byte
	channelID    string
	sourceUserID string
	heartbeats   int
}

func newMockBridge(t *testing.T, ttlMs int64) *mockBridge {
	t.Helper()
	var tokRaw [32]byte
	_, _ = rand.Read(tokRaw[:])
	token := hex.EncodeToString(tokRaw[:])

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	udpAddr, _ := net.ResolveUDPAddr("udp4", "127.0.0.1:0")
	udpConn, err := net.ListenUDP("udp4", udpAddr)
	if err != nil {
		_ = ln.Close()
		t.Fatalf("listen udp: %v", err)
	}

	b := &mockBridge{
		token:    token,
		httpLn:   ln,
		udpConn:  udpConn,
		sessions: make(map[string]*mockSession),
		frameCh:  make(chan []byte, 256),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		n := len(b.sessions)
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"mediaAddr":      b.udpConn.LocalAddr().String(),
			"sessions":       n,
			"maxSessions":    32,
			"maxPacketBytes": DefaultMaxPacketBytes,
			"headerMagic":    Magic,
			"headerVersion":  Version,
			"headerBytes":    HeaderBytes,
			"ttlMs":          ttlMs,
		})
	})
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		list := make([]SessionInfo, 0, len(b.sessions))
		for _, s := range b.sessions {
			list = append(list, SessionInfo{
				SessionID:    s.idHex,
				ChannelID:    s.channelID,
				SourceUserID: s.sourceUserID,
			})
		}
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": list})
	})
	mux.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChannelID    string `json:"channelId"`
			SourceUserID string `json:"sourceUserId"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var sid [SessionIDBytes]byte
		var tok [SessionTokenBytes]byte
		_, _ = rand.Read(sid[:])
		_, _ = rand.Read(tok[:])
		ms := &mockSession{
			idHex:        hex.EncodeToString(sid[:]),
			idRaw:        sid,
			tokenHex:     hex.EncodeToString(tok[:]),
			tokenRaw:     tok,
			channelID:    req.ChannelID,
			sourceUserID: req.SourceUserID,
		}
		b.mu.Lock()
		b.sessions[ms.idHex] = ms
		b.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sessionId":      ms.idHex,
			"sessionToken":   ms.tokenHex,
			"channelId":      ms.channelID,
			"sourceUserId":   ms.sourceUserID,
			"mediaAddr":      b.udpConn.LocalAddr().String(),
			"headerMagic":    Magic,
			"headerVersion":  Version,
			"headerBytes":    HeaderBytes,
			"maxPacketBytes": DefaultMaxPacketBytes,
			"ttlMs":          ttlMs,
		})
	})
	mux.HandleFunc("POST /v1/sessions/{id}/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		b.mu.Lock()
		s := b.sessions[id]
		if s == nil {
			b.mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "session_not_found"})
			return
		}
		s.heartbeats++
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"sessionId": id, "expiresInMs": ttlMs})
	})
	mux.HandleFunc("DELETE /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		b.mu.Lock()
		_, ok := b.sessions[id]
		if !ok {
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

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != ln.Addr().String() {
			http.Error(w, "bad host", http.StatusForbidden)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
	b.httpSrv = &http.Server{Handler: handler}
	go func() { _ = b.httpSrv.Serve(ln) }()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, _, err := udpConn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			cp := make([]byte, n)
			copy(cp, buf[:n])
			b.mu.Lock()
			b.frames = append(b.frames, cp)
			b.mu.Unlock()
			select {
			case b.frameCh <- cp:
			default:
			}
		}
	}()

	t.Cleanup(func() {
		_ = b.httpSrv.Close()
		_ = b.udpConn.Close()
	})
	return b
}

func (b *mockBridge) url() string { return "http://" + b.httpLn.Addr().String() }

func TestNewClientRejectsNonLoopbackAndBadTokens(t *testing.T) {
	validTok := strings.Repeat("a", 64)
	cases := []struct {
		name  string
		url   string
		token string
	}{
		{"https rejected", "https://127.0.0.1:8080", validTok},
		{"hostname localhost rejected", "http://localhost:8080", validTok},
		{"ipv6 loopback rejected", "http://[::1]:8080", validTok},
		{"non-loopback ip rejected", "http://192.168.1.10:8080", validTok},
		{"127.0.0.2 rejected", "http://127.0.0.2:8080", validTok},
		{"missing port rejected", "http://127.0.0.1", validTok},
		{"userinfo rejected", "http://u:p@127.0.0.1:8080", validTok},
		{"query rejected", "http://127.0.0.1:8080?x=1", validTok},
		{"short token rejected", "http://127.0.0.1:8080", "short"},
		{"crlf token rejected", "http://127.0.0.1:8080", validTok + "\r\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewClient(tc.url, tc.token); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestClientFullProtocolAndRHLPFraming(t *testing.T) {
	mb := newMockBridge(t, 30000)
	client, err := NewClient(mb.url(), mb.token)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()

	ctx := context.Background()
	h, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if !h.OK || h.HeaderMagic != "RHLP" || h.HeaderVersion != 1 || h.HeaderBytes != 54 {
		t.Fatalf("unexpected health: %+v", h)
	}

	sess, err := client.Attach(ctx, "voice-general", "bot:music")
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	defer func() { _ = sess.Detach(ctx) }()

	list, err := client.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].SessionID != sess.ID() {
		t.Fatalf("unexpected session list: %+v", list)
	}

	// Send two Opus frames and verify exact 54-byte RHLP v1 header + RTP v2 fields.
	p1 := []byte{0xfc, 0x01, 0x02, 0x03}
	p2 := []byte{0xfc, 0x04, 0x05, 0x06, 0x07}
	if err := sess.SendOpusFrame(p1, 960, true); err != nil {
		t.Fatalf("SendOpusFrame #1: %v", err)
	}
	if err := sess.SendOpusFrame(p2, 960, false); err != nil {
		t.Fatalf("SendOpusFrame #2: %v", err)
	}

	f1 := <-mb.frameCh
	f2 := <-mb.frameCh

	mb.mu.Lock()
	ms := mb.sessions[sess.ID()]
	mb.mu.Unlock()
	if ms == nil {
		t.Fatal("missing mock session")
	}

	for idx, f := range [][]byte{f1, f2} {
		if string(f[0:4]) != "RHLP" {
			t.Fatalf("frame %d bad magic: %q", idx, f[0:4])
		}
		if f[4] != 0x01 || f[5] != 0x00 {
			t.Fatalf("frame %d bad version/flags: %x %x", idx, f[4], f[5])
		}
		if !bytes.Equal(f[6:22], ms.idRaw[:]) {
			t.Fatalf("frame %d sessionId mismatch", idx)
		}
		if !bytes.Equal(f[22:54], ms.tokenRaw[:]) {
			t.Fatalf("frame %d sessionToken mismatch", idx)
		}
		rtp := f[54:]
		if rtp[0] != 0x80 {
			t.Fatalf("frame %d RTP byte0 = 0x%02x, want 0x80 (V=2)", idx, rtp[0])
		}
		pt := rtp[1] & 0x7f
		if pt != 111 {
			t.Fatalf("frame %d RTP PT = %d, want 111", idx, pt)
		}
		marker := (rtp[1] & 0x80) != 0
		if idx == 0 && !marker {
			t.Fatal("frame 0 expected marker=true")
		}
		if idx == 1 && marker {
			t.Fatal("frame 1 expected marker=false")
		}
	}

	seq1 := binary.BigEndian.Uint16(f1[56:58])
	seq2 := binary.BigEndian.Uint16(f2[56:58])
	ts1 := binary.BigEndian.Uint32(f1[58:62])
	ts2 := binary.BigEndian.Uint32(f2[58:62])
	ssrc1 := binary.BigEndian.Uint32(f1[62:66])
	ssrc2 := binary.BigEndian.Uint32(f2[62:66])
	if seq2 != seq1+1 {
		t.Fatalf("seq did not increment: %d -> %d", seq1, seq2)
	}
	if ts2 != ts1+960 {
		t.Fatalf("ts did not advance by 960: %d -> %d", ts1, ts2)
	}
	if ssrc1 != ssrc2 || ssrc1 == 0 {
		t.Fatalf("unexpected ssrc: %d vs %d", ssrc1, ssrc2)
	}
	if !bytes.Equal(f1[66:], p1) || !bytes.Equal(f2[66:], p2) {
		t.Fatal("RTP payload mismatch")
	}

	// Verify heartbeat loop.
	hbResp, err := sess.Heartbeat(ctx)
	if err != nil || hbResp.SessionID != sess.ID() {
		t.Fatalf("Heartbeat: resp=%+v err=%v", hbResp, err)
	}
	sess.StartHeartbeatLoop(ctx, 50*time.Millisecond)
	time.Sleep(140 * time.Millisecond)

	mb.mu.Lock()
	hbCount := ms.heartbeats
	mb.mu.Unlock()
	if hbCount < 2 {
		t.Fatalf("expected >=2 heartbeats, got %d", hbCount)
	}

	// Oversized payload must be rejected before sending.
	oversized := make([]byte, sess.MaxPayloadBytes()+1)
	if err := sess.SendOpusFrame(oversized, 960, false); !errors.Is(err, ErrInvalidFrame) {
		t.Fatalf("expected ErrInvalidFrame for oversized payload, got %v", err)
	}

	// Detach must be idempotent and remove session from bridge.
	if err := sess.Detach(ctx); err != nil {
		t.Fatalf("Detach #1: %v", err)
	}
	if err := sess.Detach(ctx); err != nil {
		t.Fatalf("Detach #2: %v", err)
	}
	if err := sess.SendOpusFrame(p1, 960, false); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed after detach, got %v", err)
	}
	mb.mu.Lock()
	detachedLen := len(mb.detached)
	activeLen := len(mb.sessions)
	mb.mu.Unlock()
	if detachedLen != 1 || activeLen != 0 {
		t.Fatalf("expected detached=1 active=0, got %d/%d", detachedLen, activeLen)
	}
}
