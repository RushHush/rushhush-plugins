package security

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"0.0.0.0",
		"0.1.2.3",
		"127.0.0.1",
		"127.255.255.254",
		"10.0.0.1",
		"10.255.255.255",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.0.1",
		"192.168.100.5",
		"169.254.169.254",
		"100.64.0.1",
		"224.0.0.1",
		"239.255.255.255",
		"240.0.0.1",
		"255.255.255.255",
		"192.0.2.1",
		"198.18.0.1",
		"198.51.100.1",
		"203.0.113.1",
		"::",
		"::1",
		"fc00::1",
		"fd12:3456:789a::1",
		"fe80::1",
		"ff02::1",
		"::ffff:127.0.0.1",
		"::ffff:10.0.0.5",
		"::ffff:169.254.169.254",
		"::ffff:192.168.1.1",
		"2001:db8::1",
		"2001::1",
		"2002:7f00:0001::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("failed to parse test IP %q", s)
		}
		if !IsBlockedIP(ip) {
			t.Errorf("expected IP %s to be BLOCKED", s)
		}
	}
	if !IsBlockedIP(nil) {
		t.Error("expected nil IP to be BLOCKED")
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"172.15.255.255",
		"172.32.0.1",
		"11.0.0.1",
		"2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, s := range allowed {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("failed to parse test IP %q", s)
		}
		if IsBlockedIP(ip) {
			t.Errorf("expected public IP %s to be ALLOWED", s)
		}
	}
}

func TestValidateURL(t *testing.T) {
	bad := []struct {
		url string
		err error
	}{
		{"file:///etc/passwd", ErrInvalidScheme},
		{"ftp://example.com/a.opus", ErrInvalidScheme},
		{"javascript:alert(1)", ErrInvalidScheme},
		{"http://user:pass@93.184.216.34/a.opus", ErrUserInfoNotAllowed},
		{"http://localhost/a.opus", ErrBlockedAddress},
		{"http://sub.localhost/a.opus", ErrBlockedAddress},
		{"http://127.0.0.1:8080/a.opus", ErrBlockedAddress},
		{"http://[::1]:8080/a.opus", ErrBlockedAddress},
		{"http://169.254.169.254/latest/meta-data/", ErrBlockedAddress},
		{"http://192.168.1.1/a.opus", ErrBlockedAddress},
		{"http://[::ffff:127.0.0.1]/a.opus", ErrBlockedAddress},
	}
	for _, tc := range bad {
		_, err := ValidateURL(tc.url)
		if !errors.Is(err, tc.err) {
			t.Errorf("ValidateURL(%q): got err=%v, want %v", tc.url, err, tc.err)
		}
	}
	if _, err := ValidateURL("https://example.com/music/track.opus"); err != nil {
		t.Fatalf("expected valid https URL, got %v", err)
	}
}

type staticResolver struct {
	mu      sync.Mutex
	records map[string][]string
}

func (r *staticResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list, ok := r.records[host]
	if !ok {
		return nil, fmt.Errorf("no DNS record for %s", host)
	}
	out := make([]net.IPAddr, 0, len(list))
	for _, s := range list {
		out = append(out, net.IPAddr{IP: net.ParseIP(s)})
	}
	return out, nil
}

func TestSafeHTTPClientBlocksLoopbackAndDNSRebinding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	client := NewSafeHTTPClient(SafeClientConfig{})
	if _, _, _, err := client.Open(context.Background(), srv.URL); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress for loopback httptest server, got %v", err)
	}

	// DNS returning a private IP alongside a public IP must still be blocked.
	dialCalled := false
	res := &staticResolver{
		records: map[string][]string{
			"rebind.example": {"93.184.216.34", "10.0.0.2"},
		},
	}
	client2 := NewSafeHTTPClient(SafeClientConfig{
		Resolver: res,
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialCalled = true
			return nil, fmt.Errorf("should not dial %s", addr)
		},
	})
	if _, _, _, err := client2.Open(context.Background(), "http://rebind.example/song.opus"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress for mixed private DNS, got %v", err)
	}
	if dialCalled {
		t.Fatal("DialContext must not be called when DNS includes a blocked IP")
	}
}

// serveMockHTTP writes raw HTTP responses over net.Pipe so we can test redirects,
// HTTPS downgrades, and size limits with fake public DNS IPs without touching the network.
func mockDialPipe(t *testing.T, handler func(req *http.Request) (status int, headers map[string]string, body string)) (func(ctx context.Context, network, addr string) (net.Conn, error), *[]string) {
	t.Helper()
	var mu sync.Mutex
	var dialed []string
	dialFn := func(_ context.Context, _, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, addr)
		mu.Unlock()
		cConn, sConn := net.Pipe()
		go func() {
			defer sConn.Close()
			br := bufio.NewReader(sConn)
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			status, headers, body := handler(req)
			_, _ = fmt.Fprintf(sConn, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
			for k, v := range headers {
				_, _ = fmt.Fprintf(sConn, "%s: %s\r\n", k, v)
			}
			_, _ = fmt.Fprintf(sConn, "Content-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
		}()
		return cConn, nil
	}
	return dialFn, &dialed
}

func TestSafeHTTPClientRedirectsDowngradeAndSizeLimit(t *testing.T) {
	res := &staticResolver{
		records: map[string][]string{
			"public.example": {"93.184.216.34"},
		},
	}

	// 1. Verify DialContext receives verified IP literal (not hostname) and enforces max 3 redirects.
	dialFn, dialed := mockDialPipe(t, func(req *http.Request) (int, map[string]string, string) {
		switch req.URL.Path {
		case "/r0":
			return 302, map[string]string{"Location": "/r1"}, ""
		case "/r1":
			return 302, map[string]string{"Location": "/r2"}, ""
		case "/r2":
			return 302, map[string]string{"Location": "/r3"}, ""
		case "/r3":
			return 302, map[string]string{"Location": "/r4"}, ""
		case "/r4":
			return 200, nil, "too-far"
		case "/ok3":
			return 200, nil, "hello"
		case "/big":
			return 200, nil, strings.Repeat("x", 64)
		case "/to-loopback":
			return 302, map[string]string{"Location": "http://127.0.0.1:9999/secret"}, ""
		case "/r0-ok":
			return 302, map[string]string{"Location": "/r1-ok"}, ""
		case "/r1-ok":
			return 302, map[string]string{"Location": "/r2-ok"}, ""
		case "/r2-ok":
			return 302, map[string]string{"Location": "/ok3"}, ""
		default:
			return 404, nil, "missing"
		}
	})

	client := NewSafeHTTPClient(SafeClientConfig{
		MaxRedirects: 3,
		MaxBytes:     16,
		Resolver:     res,
		DialContext:  dialFn,
	})

	// Exactly 3 redirects succeeds.
	rc, _, _, err := client.Open(context.Background(), "http://public.example/r0-ok")
	if err != nil {
		t.Fatalf("expected 3 redirects to succeed, got %v", err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(data) != "hello" {
		t.Fatalf("unexpected body=%q err=%v", data, err)
	}
	if len(*dialed) == 0 || !strings.HasPrefix((*dialed)[0], "93.184.216.34:") {
		t.Fatalf("expected DialContext to receive verified IP literal, got %v", *dialed)
	}

	// 4th redirect is rejected.
	if _, _, _, err := client.Open(context.Background(), "http://public.example/r0"); !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("expected ErrTooManyRedirects, got %v", err)
	}

	// Redirect to loopback is blocked.
	if _, _, _, err := client.Open(context.Background(), "http://public.example/to-loopback"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress on redirect, got %v", err)
	}

	// Content-Length exceeding MaxBytes is rejected immediately.
	if _, _, _, err := client.Open(context.Background(), "http://public.example/big"); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}

	// HTTPS -> HTTP downgrade must be rejected by CheckRedirect.
	httpsReq, _ := http.NewRequest(http.MethodGet, "https://public.example/start", nil)
	httpTarget, _ := http.NewRequest(http.MethodGet, "http://public.example/downgraded", nil)
	if err := client.httpClient.CheckRedirect(httpTarget, []*http.Request{httpsReq}); !errors.Is(err, ErrHTTPSDowngrade) {
		t.Fatalf("expected ErrHTTPSDowngrade, got %v", err)
	}

	// Streaming limit enforcement even when Content-Length is unknown (-1).
	chunked := &strictLimitReadCloser{
		rc:        io.NopCloser(strings.NewReader("0123456789abcdefX")),
		remaining: 16,
		limit:     16,
	}
	if _, err := io.ReadAll(chunked); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge from streaming limiter, got %v", err)
	}
}

func TestValidateLocalPath(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()

	goodFile := filepath.Join(root, "song.opus")
	if err := os.WriteFile(goodFile, []byte("opusdata"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(other, "secret.opus")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := ValidateLocalPath(goodFile, []string{root}, 1024); err != nil {
		t.Fatalf("expected allowed local file to pass, got %v", err)
	}
	if _, _, err := ValidateLocalPath(outsideFile, []string{root}, 1024); !errors.Is(err, ErrInvalidLocalPath) {
		t.Fatalf("expected outside file to be rejected, got %v", err)
	}
	if _, _, err := ValidateLocalPath(goodFile, []string{root}, 4); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected oversized local file to fail, got %v", err)
	}
	if _, _, err := ValidateLocalPath(root, nil, 1024); !errors.Is(err, ErrInvalidLocalPath) {
		t.Fatalf("expected directory path to fail, got %v", err)
	}
}
