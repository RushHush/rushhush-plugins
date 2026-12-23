// Package loopback implements the client side of RushHush's LoopbackMediaBridge
// HTTP/JSON control API and RHLP v1 UDP Opus RTP framing protocol.
package loopback

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Magic identifies RushHush loopback media frames on the UDP injection socket.
	Magic = "RHLP"
	// Version is the wire format version for loopback media frames.
	Version byte = 1
	// SessionIDBytes is the raw length of a session ID in the UDP frame header.
	SessionIDBytes = 16
	// SessionTokenBytes is the raw length of a per-session secret token in the UDP frame header.
	SessionTokenBytes = 32
	// HeaderBytes is the fixed prefix size before the RFC 3550 RTP packet:
	//   [0..4)   magic "RHLP"
	//   [4]      version (0x01)
	//   [5]      flags (0x00)
	//   [6..22)  sessionId (16 raw bytes)
	//   [22..54) sessionToken (32 raw bytes)
	HeaderBytes = 4 + 1 + 1 + SessionIDBytes + SessionTokenBytes
	// MinRTPHeaderBytes is the minimum size of an RFC 3550 RTP header without CSRCs/extensions.
	MinRTPHeaderBytes = 12

	// DefaultMaxPacketBytes matches the server's default UDP datagram cap (header + RTP).
	DefaultMaxPacketBytes = 1500
	// MaxOpusPayloadBytes matches the server's per-packet Opus payload bound.
	MaxOpusPayloadBytes = 1480
	// OpusPayloadType matches the dynamic Opus payload type registered in the SFU.
	OpusPayloadType uint8 = 111
	// OpusSampleRate is the RTP clock rate for Opus (48 kHz).
	OpusSampleRate = 48000
	// DefaultOpusSampleStep is 20ms at 48 kHz (960 samples).
	DefaultOpusSampleStep uint32 = 960

	// DefaultHeartbeatInterval is used when no custom heartbeat interval is specified.
	DefaultHeartbeatInterval = 10 * time.Second
	// DefaultHTTPTimeout bounds control-plane HTTP requests to the local bridge.
	DefaultHTTPTimeout = 5 * time.Second
	maxControlBodyRead = 64 * 1024
)

var (
	botSourceIDPattern = regexp.MustCompile(`^bot:[a-z0-9][a-z0-9_-]{0,63}$`)
	channelIDPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	strictLoopbackIPv4 = net.IPv4(127, 0, 0, 1)

	// ErrSessionClosed is returned when sending media or heartbeats on a detached session.
	ErrSessionClosed = errors.New("loopback: session is closed")
	// ErrInvalidFrame is returned when an Opus payload or RTP packet violates protocol bounds.
	ErrInvalidFrame = errors.New("loopback: invalid RTP/Opus frame")
	// ErrSessionNotFound is returned when the bridge responds with HTTP 404.
	ErrSessionNotFound = errors.New("loopback: session not found")
)

// ValidateBotSourceID checks that sourceUserID matches "bot:<id>".
func ValidateBotSourceID(sourceUserID string) error {
	if !botSourceIDPattern.MatchString(sourceUserID) {
		return fmt.Errorf("loopback: invalid bot sourceUserId %q (must match %s)", sourceUserID, botSourceIDPattern.String())
	}
	return nil
}

// ValidateChannelID checks that channelID matches the bridge's allowed pattern.
func ValidateChannelID(channelID string) error {
	if !channelIDPattern.MatchString(channelID) {
		return fmt.Errorf("loopback: invalid channelId %q (must match %s)", channelID, channelIDPattern.String())
	}
	return nil
}

func validateStrictLoopbackURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("loopback: invalid bridge URL: %w", err)
	}
	if u.Scheme != "http" {
		return nil, fmt.Errorf("loopback: bridge URL must use http scheme, got %q", u.Scheme)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("loopback: bridge URL must not contain userinfo, query, or fragment")
	}
	host := u.Hostname()
	portStr := u.Port()
	if portStr == "" {
		return nil, errors.New("loopback: bridge URL must include explicit port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("loopback: invalid bridge port %q", portStr)
	}
	ip := net.ParseIP(host)
	if ip == nil || !isStrictLoopbackIPv4(ip) || host != "127.0.0.1" {
		return nil, fmt.Errorf("loopback: bridge host must be strictly 127.0.0.1, got %q", host)
	}
	return u, nil
}

func validateStrictLoopbackUDPAddr(addr string) (*net.UDPAddr, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("loopback: invalid mediaAddr %q: %w", addr, err)
	}
	if host != "127.0.0.1" {
		return nil, fmt.Errorf("loopback: mediaAddr host must be strictly 127.0.0.1, got %q", host)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("loopback: invalid mediaAddr port %q", portStr)
	}
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, nil
}

func isStrictLoopbackIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	return v4 != nil && v4.Equal(strictLoopbackIPv4)
}

// HealthResponse mirrors GET /v1/health on LoopbackMediaBridge.
type HealthResponse struct {
	OK             bool   `json:"ok"`
	MediaAddr      string `json:"mediaAddr"`
	Sessions       int    `json:"sessions"`
	MaxSessions    int    `json:"maxSessions"`
	MaxPacketBytes int    `json:"maxPacketBytes"`
	HeaderMagic    string `json:"headerMagic"`
	HeaderVersion  byte   `json:"headerVersion"`
	HeaderBytes    int    `json:"headerBytes"`
	TTLMs          int64  `json:"ttlMs"`
}

// SessionInfo mirrors an element of GET /v1/sessions.
type SessionInfo struct {
	SessionID        string `json:"sessionId"`
	ChannelID        string `json:"channelId"`
	SourceUserID     string `json:"sourceUserId"`
	CreatedAtMs      int64  `json:"createdAtMs"`
	LastSeenMs       int64  `json:"lastSeenMs"`
	PacketsForwarded uint64 `json:"packetsForwarded"`
	BytesForwarded   uint64 `json:"bytesForwarded"`
}

type attachResponse struct {
	SessionID      string `json:"sessionId"`
	SessionToken   string `json:"sessionToken"`
	ChannelID      string `json:"channelId"`
	SourceUserID   string `json:"sourceUserId"`
	MediaAddr      string `json:"mediaAddr"`
	HeaderMagic    string `json:"headerMagic"`
	HeaderVersion  byte   `json:"headerVersion"`
	HeaderBytes    int    `json:"headerBytes"`
	MaxPacketBytes int    `json:"maxPacketBytes"`
	TTLMs          int64  `json:"ttlMs"`
}

// HeartbeatResponse mirrors POST /v1/sessions/{sessionId}/heartbeat.
type HeartbeatResponse struct {
	SessionID   string `json:"sessionId"`
	ExpiresInMs int64  `json:"expiresInMs"`
}

type detachResponse struct {
	Detached  bool   `json:"detached"`
	SessionID string `json:"sessionId"`
}

// Client communicates with a RushHush server LoopbackMediaBridge over strictly 127.0.0.1.
type Client struct {
	baseURL    string
	hostHeader string
	token      string
	httpClient *http.Client
}

// NewClient constructs a strict loopback-only client for the server bridge.
func NewClient(baseURL, token string) (*Client, error) {
	u, err := validateStrictLoopbackURL(baseURL)
	if err != nil {
		return nil, err
	}
	if len(token) < 32 {
		return nil, errors.New("loopback: bearer token must be at least 32 characters")
	}
	if strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("loopback: bearer token must not contain control characters")
	}

	dialer := &net.Dialer{Timeout: DefaultHTTPTimeout}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("loopback: invalid dial address %q: %w", addr, err)
			}
			ip := net.ParseIP(host)
			if !isStrictLoopbackIPv4(ip) {
				return nil, fmt.Errorf("loopback: refusing non-loopback dial to %q", host)
			}
			return dialer.DialContext(ctx, "tcp4", addr)
		},
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
	}

	httpClient := &http.Client{
		Transport: transport,
		Timeout:   DefaultHTTPTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	cleanBase := "http://" + u.Host
	return &Client{
		baseURL:    cleanBase,
		hostHeader: u.Host,
		token:      token,
		httpClient: httpClient,
	}, nil
}

// Close closes idle HTTP connections held by the client.
func (c *Client) Close() {
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Host = c.hostHeader
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func decodeBridgeError(status int, body []byte) error {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	if status == http.StatusNotFound && e.Error == "session_not_found" {
		return ErrSessionNotFound
	}
	if e.Error != "" && e.Message != "" {
		return fmt.Errorf("loopback: HTTP %d %s: %s", status, e.Error, e.Message)
	}
	if e.Error != "" {
		return fmt.Errorf("loopback: HTTP %d %s", status, e.Error)
	}
	return fmt.Errorf("loopback: HTTP %d", status)
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("loopback: marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}
	req, err := c.newRequest(ctx, method, path, bodyReader)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("loopback: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxControlBodyRead+1))
	if err != nil {
		return fmt.Errorf("loopback: read response: %w", err)
	}
	if len(raw) > maxControlBodyRead {
		return fmt.Errorf("loopback: response from %s %s exceeded %d bytes", method, path, maxControlBodyRead)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeBridgeError(resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("loopback: decode response: %w", err)
		}
	}
	return nil
}

// Health calls GET /v1/health.
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	var h HealthResponse
	if err := c.doJSON(ctx, http.MethodGet, "/v1/health", nil, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

// ListSessions calls GET /v1/sessions.
func (c *Client) ListSessions(ctx context.Context) ([]SessionInfo, error) {
	var resp struct {
		Sessions []SessionInfo `json:"sessions"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/sessions", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Sessions, nil
}

// Attach registers a virtual audio source via POST /v1/sessions and opens the UDP socket.
func (c *Client) Attach(ctx context.Context, channelID, sourceUserID string) (*Session, error) {
	if err := ValidateChannelID(channelID); err != nil {
		return nil, err
	}
	if err := ValidateBotSourceID(sourceUserID); err != nil {
		return nil, err
	}

	reqPayload := struct {
		ChannelID    string `json:"channelId"`
		SourceUserID string `json:"sourceUserId"`
	}{
		ChannelID:    channelID,
		SourceUserID: sourceUserID,
	}

	var resp attachResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions", reqPayload, &resp); err != nil {
		return nil, err
	}

	if resp.HeaderMagic != Magic || resp.HeaderVersion != Version || resp.HeaderBytes != HeaderBytes {
		_ = c.detachByID(context.Background(), resp.SessionID)
		return nil, fmt.Errorf("loopback: unsupported bridge frame header magic=%q version=%d bytes=%d",
			resp.HeaderMagic, resp.HeaderVersion, resp.HeaderBytes)
	}

	sidBytes, err := hex.DecodeString(resp.SessionID)
	if err != nil || len(sidBytes) != SessionIDBytes {
		_ = c.detachByID(context.Background(), resp.SessionID)
		return nil, fmt.Errorf("loopback: invalid sessionId length/hex")
	}
	tokBytes, err := hex.DecodeString(resp.SessionToken)
	if err != nil || len(tokBytes) != SessionTokenBytes {
		_ = c.detachByID(context.Background(), resp.SessionID)
		return nil, fmt.Errorf("loopback: invalid sessionToken length/hex")
	}

	udpAddr, err := validateStrictLoopbackUDPAddr(resp.MediaAddr)
	if err != nil {
		_ = c.detachByID(context.Background(), resp.SessionID)
		return nil, err
	}

	maxPacketBytes := resp.MaxPacketBytes
	if maxPacketBytes <= 0 || maxPacketBytes > DefaultMaxPacketBytes {
		maxPacketBytes = DefaultMaxPacketBytes
	}
	if maxPacketBytes < HeaderBytes+MinRTPHeaderBytes {
		_ = c.detachByID(context.Background(), resp.SessionID)
		return nil, fmt.Errorf("loopback: bridge maxPacketBytes %d too small", maxPacketBytes)
	}

	conn, err := net.DialUDP("udp4", nil, udpAddr)
	if err != nil {
		_ = c.detachByID(context.Background(), resp.SessionID)
		return nil, fmt.Errorf("loopback: dial udp %s: %w", udpAddr, err)
	}

	var sid [SessionIDBytes]byte
	var tok [SessionTokenBytes]byte
	copy(sid[:], sidBytes)
	copy(tok[:], tokBytes)

	var ssrcBuf [4]byte
	_, _ = rand.Read(ssrcBuf[:])
	ssrc := binary.BigEndian.Uint32(ssrcBuf[:])
	if ssrc == 0 {
		ssrc = 1
	}

	var seqBuf [2]byte
	_, _ = rand.Read(seqBuf[:])
	seq := binary.BigEndian.Uint16(seqBuf[:])

	var tsBuf [4]byte
	_, _ = rand.Read(tsBuf[:])
	ts := binary.BigEndian.Uint32(tsBuf[:])

	ttl := time.Duration(resp.TTLMs) * time.Millisecond
	if ttl <= 0 {
		ttl = 30 * time.Second
	}

	return &Session{
		client:         c,
		sessionID:      sid,
		sessionIDHex:   resp.SessionID,
		sessionToken:   tok,
		channelID:      resp.ChannelID,
		sourceUserID:   resp.SourceUserID,
		mediaAddr:      resp.MediaAddr,
		maxPacketBytes: maxPacketBytes,
		ttl:            ttl,
		udpConn:        conn,
		ssrc:           ssrc,
		seq:            seq,
		timestamp:      ts,
		payloadType:    OpusPayloadType,
		stopCh:         make(chan struct{}),
	}, nil
}

func (c *Client) detachByID(ctx context.Context, sessionIDHex string) error {
	if sessionIDHex == "" {
		return nil
	}
	var resp detachResponse
	err := c.doJSON(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(sessionIDHex), nil, &resp)
	if errors.Is(err, ErrSessionNotFound) {
		return nil
	}
	return err
}

// Session represents an attached virtual audio source on LoopbackMediaBridge.
type Session struct {
	client         *Client
	sessionID      [SessionIDBytes]byte
	sessionIDHex   string
	sessionToken   [SessionTokenBytes]byte
	channelID      string
	sourceUserID   string
	mediaAddr      string
	maxPacketBytes int
	ttl            time.Duration
	udpConn        *net.UDPConn

	rtpMu       sync.Mutex
	ssrc        uint32
	seq         uint16
	timestamp   uint32
	payloadType uint8

	packetsSent atomic.Uint64
	bytesSent   atomic.Uint64
	closed      atomic.Bool

	hbOnce    sync.Once
	stopCh    chan struct{}
	hbWG      sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// ID returns the hex session ID.
func (s *Session) ID() string { return s.sessionIDHex }

// ChannelID returns the channel this session is attached to.
func (s *Session) ChannelID() string { return s.channelID }

// SourceUserID returns the virtual bot source user ID.
func (s *Session) SourceUserID() string { return s.sourceUserID }

// MediaAddr returns the bridge UDP address ("127.0.0.1:<port>").
func (s *Session) MediaAddr() string { return s.mediaAddr }

// TTL returns the bridge session TTL.
func (s *Session) TTL() time.Duration { return s.ttl }

// MaxPacketBytes returns the maximum accepted UDP datagram size.
func (s *Session) MaxPacketBytes() int { return s.maxPacketBytes }

// MaxPayloadBytes returns the maximum Opus payload size that fits in a single RHLP+RTP datagram.
func (s *Session) MaxPayloadBytes() int {
	limit := s.maxPacketBytes - HeaderBytes - MinRTPHeaderBytes
	if limit > MaxOpusPayloadBytes {
		limit = MaxOpusPayloadBytes
	}
	return limit
}

// PacketsSent returns the number of UDP RTP frames sent on this session.
func (s *Session) PacketsSent() uint64 { return s.packetsSent.Load() }

// BytesSent returns the total Opus payload bytes sent on this session.
func (s *Session) BytesSent() uint64 { return s.bytesSent.Load() }

// Closed reports whether the session has been detached or closed.
func (s *Session) Closed() bool { return s.closed.Load() }

// Heartbeat sends POST /v1/sessions/{sessionId}/heartbeat.
func (s *Session) Heartbeat(ctx context.Context) (*HeartbeatResponse, error) {
	if s.closed.Load() {
		return nil, ErrSessionClosed
	}
	var resp HeartbeatResponse
	path := "/v1/sessions/" + url.PathEscape(s.sessionIDHex) + "/heartbeat"
	if err := s.client.doJSON(ctx, http.MethodPost, path, nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// StartHeartbeatLoop starts a single background heartbeat goroutine for the session.
// If interval is <= 0 or larger than ttl/3, it is clamped to ttl/3 (min 50ms).
func (s *Session) StartHeartbeatLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultHeartbeatInterval
	}
	if maxInterval := s.ttl / 3; maxInterval > 0 && interval > maxInterval {
		interval = maxInterval
	}
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	s.hbOnce.Do(func() {
		s.hbWG.Add(1)
		go func() {
			defer s.hbWG.Done()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-s.stopCh:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if s.closed.Load() {
						return
					}
					hbCtx, cancel := context.WithTimeout(ctx, DefaultHTTPTimeout)
					_, err := s.Heartbeat(hbCtx)
					cancel()
					if errors.Is(err, ErrSessionNotFound) {
						s.markClosedLocal()
						return
					}
				}
			}
		}()
	})
}

func (s *Session) markClosedLocal() {
	if s.closed.CompareAndSwap(false, true) {
		close(s.stopCh)
		if s.udpConn != nil {
			_ = s.udpConn.Close()
		}
	}
}

// SendOpusFrame wraps a single raw Opus packet in an RFC 3550 RTP v2 packet (PT=111)
// and transmits it with the 54-byte RHLP v1 header over UDP loopback.
func (s *Session) SendOpusFrame(payload []byte, samples uint32, marker bool) error {
	if s.closed.Load() {
		return ErrSessionClosed
	}
	if len(payload) == 0 || len(payload) > s.MaxPayloadBytes() {
		return fmt.Errorf("%w: payload length %d outside [1, %d]", ErrInvalidFrame, len(payload), s.MaxPayloadBytes())
	}
	if samples == 0 {
		samples = DefaultOpusSampleStep
	}

	s.rtpMu.Lock()
	seq := s.seq
	ts := s.timestamp
	ssrc := s.ssrc
	pt := s.payloadType
	s.seq++
	s.timestamp += samples
	s.rtpMu.Unlock()

	rtpBytes, err := BuildRTPPacket(ssrc, seq, ts, pt, marker, payload)
	if err != nil {
		return err
	}
	frame := EncodeFrame(s.sessionID, s.sessionToken, rtpBytes)
	if len(frame) > s.maxPacketBytes {
		return fmt.Errorf("%w: frame length %d exceeds max %d", ErrInvalidFrame, len(frame), s.maxPacketBytes)
	}
	if s.closed.Load() {
		return ErrSessionClosed
	}
	if _, err := s.udpConn.Write(frame); err != nil {
		if s.closed.Load() || errors.Is(err, net.ErrClosed) {
			return ErrSessionClosed
		}
		return fmt.Errorf("loopback: write udp frame: %w", err)
	}
	s.packetsSent.Add(1)
	s.bytesSent.Add(uint64(len(payload)))
	return nil
}

// SendRawRTP wraps a caller-supplied RFC 3550 RTP v2 packet in the 54-byte RHLP v1 header.
func (s *Session) SendRawRTP(rtpBytes []byte) error {
	if s.closed.Load() {
		return ErrSessionClosed
	}
	if len(rtpBytes) < MinRTPHeaderBytes+1 {
		return fmt.Errorf("%w: RTP packet too short (%d bytes)", ErrInvalidFrame, len(rtpBytes))
	}
	if rtpBytes[0]>>6 != 2 {
		return fmt.Errorf("%w: RTP version must be 2", ErrInvalidFrame)
	}
	pt := rtpBytes[1] & 0x7f
	if pt < 96 || pt > 127 {
		return fmt.Errorf("%w: RTP payload type %d outside dynamic range [96, 127]", ErrInvalidFrame, pt)
	}
	frame := EncodeFrame(s.sessionID, s.sessionToken, rtpBytes)
	if len(frame) > s.maxPacketBytes {
		return fmt.Errorf("%w: frame length %d exceeds max %d", ErrInvalidFrame, len(frame), s.maxPacketBytes)
	}
	if _, err := s.udpConn.Write(frame); err != nil {
		if s.closed.Load() || errors.Is(err, net.ErrClosed) {
			return ErrSessionClosed
		}
		return fmt.Errorf("loopback: write udp frame: %w", err)
	}
	s.packetsSent.Add(1)
	s.bytesSent.Add(uint64(len(rtpBytes) - MinRTPHeaderBytes))
	return nil
}

// Detach stops the heartbeat loop, closes the UDP socket, and sends DELETE /v1/sessions/{id}.
// It is idempotent and treats HTTP 404 as already detached.
func (s *Session) Detach(ctx context.Context) error {
	s.closeOnce.Do(func() {
		s.markClosedLocal()
		s.hbWG.Wait()
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), DefaultHTTPTimeout)
			defer cancel()
		}
		s.closeErr = s.client.detachByID(ctx, s.sessionIDHex)
	})
	return s.closeErr
}

// EncodeFrame builds the exact 54-byte RHLP v1 header followed by rtpBytes.
func EncodeFrame(sessionID [SessionIDBytes]byte, sessionToken [SessionTokenBytes]byte, rtpBytes []byte) []byte {
	frame := make([]byte, HeaderBytes+len(rtpBytes))
	copy(frame[0:4], Magic)
	frame[4] = Version
	frame[5] = 0
	copy(frame[6:22], sessionID[:])
	copy(frame[22:54], sessionToken[:])
	copy(frame[54:], rtpBytes)
	return frame
}

// BuildRTPPacket serializes a minimal RFC 3550 RTP v2 packet with no CSRCs or extensions.
func BuildRTPPacket(ssrc uint32, seq uint16, timestamp uint32, payloadType uint8, marker bool, payload []byte) ([]byte, error) {
	if len(payload) == 0 || len(payload) > MaxOpusPayloadBytes {
		return nil, fmt.Errorf("%w: payload length %d outside [1, %d]", ErrInvalidFrame, len(payload), MaxOpusPayloadBytes)
	}
	if payloadType < 96 || payloadType > 127 {
		return nil, fmt.Errorf("%w: payload type %d outside [96, 127]", ErrInvalidFrame, payloadType)
	}
	pkt := make([]byte, MinRTPHeaderBytes+len(payload))
	pkt[0] = 0x80 // V=2, P=0, X=0, CC=0
	pkt[1] = payloadType & 0x7f
	if marker {
		pkt[1] |= 0x80
	}
	binary.BigEndian.PutUint16(pkt[2:4], seq)
	binary.BigEndian.PutUint32(pkt[4:8], timestamp)
	binary.BigEndian.PutUint32(pkt[8:12], ssrc)
	copy(pkt[12:], payload)
	return pkt, nil
}
