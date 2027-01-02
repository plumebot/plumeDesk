//go:build windows

package main

import (
	"archive/zip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/gorilla/websocket"
)

func TestNotifyIconDataWSize(t *testing.T) {
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 168 {
		t.Fatalf("notifyIconDataW size = %d, want 168 (Win32 V1)", got)
	}
}

func TestToWSURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "ws://127.0.0.1:8443/ws"},
		{"HTTPS://example.com:8443", "wss://example.com:8443/ws"},
		{"https://example.com/ws", "wss://example.com/ws"},
		{"http://192.168.1.10:8443/", "ws://192.168.1.10:8443/ws"},
		{"ws://10.0.0.1:8443/ws/", "ws://10.0.0.1:8443/ws"},
		{"192.168.1.2:8443", "ws://192.168.1.2:8443/ws"},
	}
	for _, tc := range cases {
		if got := toWSURL(tc.in); got != tc.want {
			t.Fatalf("toWSURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUpdaterValidation(t *testing.T) {
	if err := downloadAndApplyUpdate(nil, nil, "http://example.com/a.zip", strings.Repeat("a", 64)); err == nil {
		t.Fatalf("expected HTTP update URL to be rejected")
	}
	if err := downloadAndApplyUpdate(nil, nil, "https://example.com/a.zip", ""); err == nil {
		t.Fatalf("expected empty SHA-256 to be rejected")
	}
	if err := downloadAndApplyUpdate(nil, nil, "https://example.com/a.zip", "not-a-sha"); err == nil {
		t.Fatalf("expected invalid SHA-256 to be rejected")
	}
}

func TestUnzipDirBlocksZipSlip(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "evil.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatalf("create entry: %v", err)
	}
	_, _ = w.Write([]byte("pwned"))
	_ = zw.Close()
	_ = f.Close()

	if err := unzipDir(zipPath, filepath.Join(dir, "out")); err == nil {
		t.Fatalf("expected zip-slip path to be rejected")
	}
}

func TestTLSProxySelfSignedHTTPAndWS(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/server-info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"server_name":"SelfSignedTest"}`))
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		mt, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		_ = c.WriteMessage(mt, append([]byte("echo:"), data...))
	})
	ts := httptest.NewTLSServer(mux)
	defer ts.Close()

	app := NewApp()
	if app.proxy == nil {
		t.Fatalf("expected tlsProxy initialized")
	}
	defer app.proxy.Close()

	// Untrusted host must NOT be rewritten.
	if got := app.ResolveServerURL(ts.URL); got != ts.URL {
		t.Fatalf("expected untrusted URL unchanged, got %s", got)
	}

	// Wrong secret must return 403.
	targetHostPort := strings.TrimPrefix(ts.URL, "https://")
	respBadSec, err := http.Get("http://" + app.proxy.addr + "/t/wrongsecret/https/" + targetHostPort + "/api/server-info")
	if err != nil {
		t.Fatalf("bad secret request failed: %v", err)
	}
	_ = respBadSec.Body.Close()
	if respBadSec.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad secret, got %d", respBadSec.StatusCode)
	}

	// Valid secret for untrusted host must return 403.
	respUntrusted, err := http.Get("http://" + app.proxy.addr + "/t/" + app.proxy.secret + "/https/" + targetHostPort + "/api/server-info")
	if err != nil {
		t.Fatalf("untrusted host request failed: %v", err)
	}
	_ = respUntrusted.Body.Close()
	if respUntrusted.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted host, got %d", respUntrusted.StatusCode)
	}

	// Trust 127.0.0.1 and verify HTTP + WS proxying.
	app.TrustCertHost("127.0.0.1", true)
	proxiedHTTP := app.ResolveServerURL(ts.URL)
	if !strings.HasPrefix(proxiedHTTP, "http://"+app.proxy.addr+"/t/") {
		t.Fatalf("expected rewritten proxy HTTP URL, got %s", proxiedHTTP)
	}
	resp, err := http.Get(proxiedHTTP + "/api/server-info")
	if err != nil {
		t.Fatalf("proxied HTTP GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, string(body))
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload["server_name"] != "SelfSignedTest" {
		t.Fatalf("unexpected proxied JSON: %v %s", err, string(body))
	}

	wsOrig := "wss://" + targetHostPort + "/ws"
	proxiedWS := app.ResolveServerURL(wsOrig)
	if !strings.HasPrefix(proxiedWS, "ws://"+app.proxy.addr+"/t/") {
		t.Fatalf("expected rewritten proxy WS URL, got %s", proxiedWS)
	}
	wsConn, _, err := websocket.DefaultDialer.Dial(proxiedWS, http.Header{"Origin": []string{"http://wails.localhost"}})
	if err != nil {
		t.Fatalf("proxied WS dial failed: %v", err)
	}
	defer wsConn.Close()
	if err := wsConn.WriteMessage(websocket.TextMessage, []byte("ping")); err != nil {
		t.Fatalf("ws write failed: %v", err)
	}
	_, echoed, err := wsConn.ReadMessage()
	if err != nil || string(echoed) != "echo:ping" {
		t.Fatalf("unexpected ws echo: err=%v got=%q", err, string(echoed))
	}
}

func TestWindowsProxyParsingAndBypass(t *testing.T) {
	if got := parseProxyServerValue("127.0.0.1:7890", "https"); got != "http://127.0.0.1:7890" {
		t.Fatalf("single proxy mismatch: %q", got)
	}
	multi := "http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892"
	if got := parseProxyServerValue(multi, "https"); got != "http://127.0.0.1:7891" {
		t.Fatalf("https multi proxy mismatch: %q", got)
	}
	if got := parseProxyServerValue(multi, "http"); got != "http://127.0.0.1:7890" {
		t.Fatalf("http multi proxy mismatch: %q", got)
	}
	if got := parseProxyServerValue("socks=127.0.0.1:1080", "https"); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("socks proxy mismatch: %q", got)
	}

	settings := winProxySettings{
		Enabled:  true,
		Server:   "127.0.0.1:7890",
		Override: "<local>;*.internal.corp;192.168.*",
	}
	// Clear env vars so we strictly test Windows registry settings parsing.
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}

	ghURL, _ := url.Parse("https://github.com/plumebot/plumeDesk")
	pu, err := windowsSystemProxyURLFrom(ghURL, settings)
	if err != nil || pu == nil || pu.String() != "http://127.0.0.1:7890" {
		t.Fatalf("expected github routed via proxy, got pu=%v err=%v", pu, err)
	}

	for _, bypass := range []string{
		"http://127.0.0.1:8443/api/server-info",
		"http://192.168.1.20:8443/api/server-info",
		"https://nas.internal.corp:8443",
		"http://intranet:8443",
	} {
		u, _ := url.Parse(bypass)
		got, gerr := windowsSystemProxyURLFrom(u, settings)
		if gerr != nil || got != nil {
			t.Fatalf("expected %s to bypass proxy, got %v err=%v", bypass, got, gerr)
		}
	}
}

func TestFetchUpdateManifestRacingAndFallback(t *testing.T) {
	badSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer badSrv.Close()

	goodSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"0.2.0","channel":"stable"}`))
	}))
	defer goodSrv.Close()

	client := goodSrv.Client()
	tr := client.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.InsecureSkipVerify = true
	client.Transport = tr
	client.Timeout = 5 * time.Second

	res, err := fetchUpdateManifest(
		[]string{badSrv.URL + "/m.json", goodSrv.URL + "/m.json"},
		false,
		client,
		nil,
	)
	if err != nil {
		t.Fatalf("fetchUpdateManifest failed: %v", err)
	}
	if res.UsedURL != goodSrv.URL+"/m.json" || !strings.Contains(res.Body, `"0.2.0"`) {
		t.Fatalf("unexpected manifest race result: %+v", res)
	}
}

func TestServiceQueryDoesNotPanic(t *testing.T) {
	_ = isHostServiceInstalled()
	_ = isHostServiceRunning()
}

func TestSetProxyCORSWhitelist(t *testing.T) {
	for _, allowed := range []string{"http://wails.localhost", "https://wails.localhost"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/test", nil)
		req.Header.Set("Origin", allowed)
		rec := httptest.NewRecorder()
		setProxyCORS(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != allowed {
			t.Fatalf("expected CORS header %q for origin %q, got %q", allowed, allowed, got)
		}
	}
	for _, blocked := range []string{"", "https://evil.example", "http://127.0.0.1:8080", "http://wails.localhost.evil.com"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/test", nil)
		if blocked != "" {
			req.Header.Set("Origin", blocked)
		}
		rec := httptest.NewRecorder()
		setProxyCORS(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("expected empty CORS header for origin %q, got %q", blocked, got)
		}
	}
}

func TestTLSProxyPreservesEncodedSlash(t *testing.T) {
	var gotEscaped string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscaped = r.URL.EscapedPath()
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	app := NewApp()
	if app.proxy == nil {
		t.Fatalf("expected tlsProxy initialized")
	}
	defer app.proxy.Close()

	app.TrustCertHost("127.0.0.1", true)
	proxied := app.ResolveServerURL(ts.URL + "/api/files/dir%2Fsub/item.txt")
	resp, err := http.Get(proxied)
	if err != nil {
		t.Fatalf("proxied request failed: %v", err)
	}
	_ = resp.Body.Close()
	if gotEscaped != "/api/files/dir%2Fsub/item.txt" {
		t.Fatalf("expected escaped path preserved, got %q", gotEscaped)
	}
}

func TestEscapeBatchSetValue(t *testing.T) {
	got, err := escapeBatchSetValue(`C:\Users\a%b!c\PlumeDesk`)
	if err != nil || got != `C:\Users\a%%b!c\PlumeDesk` {
		t.Fatalf("unexpected escaped value: got=%q err=%v", got, err)
	}
	for _, bad := range []string{`C:\a"b`, "C:\\a\nb", "C:\\a\rb", "C:\\a\x00b"} {
		if _, err := escapeBatchSetValue(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestHostManagerStatusPrefersRealLog(t *testing.T) {
	m := newHostManager()
	m.mu.Lock()
	m.running = true
	m.lastLog = "connected to wss://relay.example/ws"
	m.mu.Unlock()
	st := m.Status()
	if st.LastLog != "connected to wss://relay.example/ws" {
		t.Fatalf("expected real lastLog, got %q", st.LastLog)
	}
}
