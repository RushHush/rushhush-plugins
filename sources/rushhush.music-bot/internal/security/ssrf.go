// Package security provides SSRF-safe URL validation, HTTP downloading, and local file path checks.
package security

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultMaxRedirects caps HTTP redirect hops during media fetches.
	DefaultMaxRedirects = 3
	// DefaultMaxDownloadBytes caps single-track remote downloads and local file sizes (64 MiB).
	DefaultMaxDownloadBytes int64 = 64 << 20
	// DefaultConnectTimeout bounds DNS lookup and TCP connection establishment.
	DefaultConnectTimeout = 10 * time.Second
	// DefaultRequestTimeout bounds the initial HTTP request round trip up to headers.
	DefaultRequestTimeout = 30 * time.Second
)

var (
	// ErrInvalidScheme indicates a URL scheme other than http/https.
	ErrInvalidScheme = errors.New("ssrf: only http and https URLs are allowed")
	// ErrBlockedAddress indicates a loopback, private, link-local, multicast, or reserved address.
	ErrBlockedAddress = errors.New("ssrf: target address is blocked")
	// ErrTooManyRedirects indicates exceeding the configured redirect limit.
	ErrTooManyRedirects = errors.New("ssrf: too many redirects")
	// ErrHTTPSDowngrade indicates a redirect from https to http.
	ErrHTTPSDowngrade = errors.New("ssrf: HTTPS to HTTP redirect downgrade is blocked")
	// ErrFileTooLarge indicates a remote stream or local file exceeded the configured size limit.
	ErrFileTooLarge = errors.New("ssrf: file exceeds maximum allowed size")
	// ErrInvalidLocalPath indicates a disallowed or non-regular local path.
	ErrInvalidLocalPath = errors.New("security: invalid local file path")
	// ErrUserInfoNotAllowed indicates embedded credentials in a URL.
	ErrUserInfoNotAllowed = errors.New("ssrf: embedded URL credentials are not allowed")

	blockedPrefixes = mustParsePrefixes(
		// IPv4 non-public / special-use ranges (RFC 1918, RFC 3927, RFC 5737, RFC 6598, RFC 6890).
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.0.0.0/24",
		"192.0.2.0/24",
		"192.168.0.0/16",
		"198.18.0.0/15",
		"198.51.100.0/24",
		"203.0.113.0/24",
		"224.0.0.0/4",
		"240.0.0.0/4",
		"255.255.255.255/32",
		// IPv6 non-public / special-use ranges.
		"::/128",
		"::1/128",
		"fc00::/7",
		"fe80::/10",
		"ff00::/8",
		"2001:db8::/32",
		"2001::/32", // Teredo (can embed IPv4)
		"2002::/16", // 6to4 (can embed IPv4)
	)
)

func mustParsePrefixes(raw ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			panic(fmt.Sprintf("invalid prefix %q: %v", s, err))
		}
		out = append(out, p)
	}
	return out
}

// IsBlockedIP reports whether ip is nil, invalid, loopback, private, link-local,
// multicast, unspecified, or otherwise disallowed for outbound media fetches.
// IPv4-mapped IPv6 addresses (e.g. ::ffff:127.0.0.1) are unmapped before checking.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return IsBlockedAddr(addr)
}

// IsBlockedAddr is the netip.Addr equivalent of IsBlockedIP.
func IsBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	// Strip IPv6 zones (e.g. fe80::1%eth0) and unmap IPv4-in-IPv6 (::ffff:127.0.0.1).
	addr = addr.WithZone("").Unmap()
	if addr.IsUnspecified() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ValidateURL parses and checks URL scheme, host, credentials, and literal blocked IPs.
// DNS-based IP verification is additionally enforced inside the safe HTTP client's DialContext.
func ValidateURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, errors.New("ssrf: empty URL")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return nil, errors.New("ssrf: URL contains control characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("ssrf: invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidScheme, u.Scheme)
	}
	if u.User != nil {
		return nil, ErrUserInfoNotAllowed
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return nil, errors.New("ssrf: URL host is empty")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, fmt.Errorf("%w: %q", ErrBlockedAddress, host)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("ssrf: invalid port %q", port)
		}
	}
	if addr, err := netip.ParseAddr(u.Hostname()); err == nil {
		if IsBlockedAddr(addr) {
			return nil, fmt.Errorf("%w: %s", ErrBlockedAddress, addr.String())
		}
	}
	return u, nil
}

// Resolver abstracts DNS lookup for SSRF checking and deterministic unit testing.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// SafeClientConfig configures an SSRF-safe HTTP downloader.
type SafeClientConfig struct {
	MaxRedirects   int
	MaxBytes       int64
	ConnectTimeout time.Duration
	RequestTimeout time.Duration
	Resolver       Resolver
	// DialContext, when non-nil, replaces the underlying TCP dialer after IP verification.
	// The addr passed in always uses a verified IP literal rather than the hostname.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	UserAgent   string
}

// SafeHTTPClient downloads remote audio streams with DNS/IP SSRF blocking,
// redirect limits, HTTPS-downgrade prevention, and streaming size caps.
type SafeHTTPClient struct {
	cfg        SafeClientConfig
	httpClient *http.Client
}

// NewSafeHTTPClient builds a SafeHTTPClient with secure defaults.
func NewSafeHTTPClient(cfg SafeClientConfig) *SafeHTTPClient {
	if cfg.MaxRedirects <= 0 {
		cfg.MaxRedirects = DefaultMaxRedirects
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = DefaultMaxDownloadBytes
	}
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = DefaultConnectTimeout
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = DefaultRequestTimeout
	}
	if cfg.Resolver == nil {
		cfg.Resolver = net.DefaultResolver
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "rushhush-music-bot/0.1.0"
	}

	baseDialer := &net.Dialer{Timeout: cfg.ConnectTimeout, KeepAlive: 30 * time.Second}
	dialFn := cfg.DialContext
	if dialFn == nil {
		dialFn = baseDialer.DialContext
	}

	transport := &http.Transport{
		Proxy: nil, // Never honor HTTP_PROXY/HTTPS_PROXY to avoid SSRF bypasses.
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("ssrf: invalid target %q: %w", addr, err)
			}
			cleanHost := strings.TrimSuffix(strings.ToLower(host), ".")
			if cleanHost == "localhost" || strings.HasSuffix(cleanHost, ".localhost") {
				return nil, fmt.Errorf("%w: %q", ErrBlockedAddress, host)
			}

			var verifiedIPs []netip.Addr
			if lit, err := netip.ParseAddr(host); err == nil {
				if IsBlockedAddr(lit) {
					return nil, fmt.Errorf("%w: %s", ErrBlockedAddress, lit.String())
				}
				verifiedIPs = append(verifiedIPs, lit.WithZone("").Unmap())
			} else {
				ips, err := cfg.Resolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, fmt.Errorf("ssrf: DNS lookup failed for %q: %w", host, err)
				}
				if len(ips) == 0 {
					return nil, fmt.Errorf("ssrf: DNS lookup returned no addresses for %q", host)
				}
				for _, ipAddr := range ips {
					if IsBlockedIP(ipAddr.IP) {
						return nil, fmt.Errorf("%w: %s resolved to %s", ErrBlockedAddress, host, ipAddr.IP.String())
					}
					a, _ := netip.AddrFromSlice(ipAddr.IP)
					verifiedIPs = append(verifiedIPs, a.WithZone("").Unmap())
				}
			}

			var lastErr error
			for _, ip := range verifiedIPs {
				target := net.JoinHostPort(ip.String(), port)
				conn, err := dialFn(ctx, network, target)
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   cfg.ConnectTimeout,
		ResponseHeaderTimeout: cfg.RequestTimeout,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
	}

	httpClient := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// len(via) counts prior requests already sent; allow up to cfg.MaxRedirects hops.
			if len(via) > cfg.MaxRedirects {
				return fmt.Errorf("%w (max %d)", ErrTooManyRedirects, cfg.MaxRedirects)
			}
			if _, err := ValidateURL(req.URL.String()); err != nil {
				return err
			}
			newScheme := strings.ToLower(req.URL.Scheme)
			for _, prev := range via {
				if strings.EqualFold(prev.URL.Scheme, "https") && newScheme == "http" {
					return ErrHTTPSDowngrade
				}
			}
			return nil
		},
	}

	return &SafeHTTPClient{
		cfg:        cfg,
		httpClient: httpClient,
	}
}

// MaxBytes returns the configured download size limit.
func (c *SafeHTTPClient) MaxBytes() int64 { return c.cfg.MaxBytes }

// MaxRedirects returns the configured redirect limit.
func (c *SafeHTTPClient) MaxRedirects() int { return c.cfg.MaxRedirects }

// Open performs an SSRF-safe HTTP GET request and returns a size-bounded body reader.
func (c *SafeHTTPClient) Open(ctx context.Context, rawURL string) (io.ReadCloser, string, int64, error) {
	parsed, err := ValidateURL(rawURL)
	if err != nil {
		return nil, "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, "", 0, fmt.Errorf("ssrf: build request: %w", err)
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, "", 0, fmt.Errorf("ssrf: unexpected HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > c.cfg.MaxBytes {
		_ = resp.Body.Close()
		return nil, "", 0, fmt.Errorf("%w: content-length %d > %d", ErrFileTooLarge, resp.ContentLength, c.cfg.MaxBytes)
	}

	limited := &strictLimitReadCloser{
		rc:        resp.Body,
		remaining: c.cfg.MaxBytes,
		limit:     c.cfg.MaxBytes,
	}
	return limited, resp.Header.Get("Content-Type"), resp.ContentLength, nil
}

type strictLimitReadCloser struct {
	rc        io.ReadCloser
	remaining int64
	limit     int64
}

func (l *strictLimitReadCloser) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if l.remaining <= 0 {
		var probe [1]byte
		n, err := l.rc.Read(probe[:])
		if n > 0 {
			return 0, fmt.Errorf("%w: limit %d bytes", ErrFileTooLarge, l.limit)
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.rc.Read(p)
	l.remaining -= int64(n)
	return n, err
}

func (l *strictLimitReadCloser) Close() error {
	return l.rc.Close()
}

// ValidateLocalPath resolves rawPath (including symlinks), ensures it points to a regular file
// within maxBytes, and enforces allowedRoots when non-empty.
func ValidateLocalPath(rawPath string, allowedRoots []string, maxBytes int64) (string, os.FileInfo, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", nil, fmt.Errorf("%w: empty or malformed path", ErrInvalidLocalPath)
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalidLocalPath, err)
	}
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalidLocalPath, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalidLocalPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%w: %q is not a regular file", ErrInvalidLocalPath, rawPath)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return "", nil, fmt.Errorf("%w: %d > %d bytes", ErrFileTooLarge, info.Size(), maxBytes)
	}

	if len(allowedRoots) > 0 {
		allowed := false
		for _, root := range allowedRoots {
			r := strings.TrimSpace(root)
			if r == "" {
				continue
			}
			rootAbs, err := filepath.Abs(r)
			if err != nil {
				continue
			}
			rootResolved, err := filepath.EvalSymlinks(rootAbs)
			if err != nil {
				continue
			}
			rel, err := filepath.Rel(rootResolved, resolved)
			if err != nil {
				continue
			}
			if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", nil, fmt.Errorf("%w: %q is outside allowed media directories", ErrInvalidLocalPath, rawPath)
		}
	}

	return resolved, info, nil
}
