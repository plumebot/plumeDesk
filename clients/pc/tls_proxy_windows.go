//go:build windows

package main

import (
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	wsIOBufferSize    = 32 * 1024
	maxWSMessageBytes = 16 << 20 // 16 MiB
)

var wsCopyBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, wsIOBufferSize)
		return &b
	},
}

type tlsProxy struct {
	addr      string
	secret    string
	server    *http.Server
	isTrusted func(host string) bool
	transport *http.Transport
	dialer    *websocket.Dialer
	upgrader  websocket.Upgrader
	closeOnce sync.Once
}

func isAllowedProxyOrigin(origin string) bool {
	switch strings.ToLower(strings.TrimSpace(origin)) {
	case "http://wails.localhost", "https://wails.localhost":
		return true
	default:
		return false
	}
}

func newTLSProxy(isTrusted func(host string) bool) (*tlsProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var sb [16]byte
	if _, err := rand.Read(sb[:]); err != nil {
		_ = ln.Close()
		return nil, err
	}
	tlsCfg := &tls.Config{
		InsecureSkipVerify: true, // Only used for hosts explicitly trusted via isTrusted().
		MinVersion:         tls.VersionTLS12,
	}
	tr := newProxyAwareTransport(tlsCfg)
	p := &tlsProxy{
		addr:      ln.Addr().String(),
		secret:    hex.EncodeToString(sb[:]),
		isTrusted: isTrusted,
		transport: tr,
		dialer: &websocket.Dialer{
			Proxy:            tr.Proxy,
			NetDialContext:   tr.DialContext,
			TLSClientConfig:  tlsCfg,
			HandshakeTimeout: 10 * time.Second,
			ReadBufferSize:   wsIOBufferSize,
			WriteBufferSize:  wsIOBufferSize,
		},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  wsIOBufferSize,
			WriteBufferSize: wsIOBufferSize,
			CheckOrigin: func(r *http.Request) bool {
				origin := strings.TrimSpace(r.Header.Get("Origin"))
				if origin == "" {
					return true
				}
				u, perr := url.Parse(origin)
				if perr != nil {
					return false
				}
				host := strings.ToLower(u.Hostname())
				return host == "wails.localhost" || host == "127.0.0.1" || host == "localhost"
			},
		},
	}
	p.server = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = p.server.Serve(ln)
	}()
	return p, nil
}

func (p *tlsProxy) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		_ = p.server.Close()
		p.transport.CloseIdleConnections()
	})
}

func (p *tlsProxy) ResolveURL(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if p == nil || s == "" {
		return rawURL
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return rawURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "wss" {
		return rawURL
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || p.isTrusted == nil || !p.isTrusted(host) {
		return rawURL
	}
	localScheme := "http"
	if scheme == "wss" {
		localScheme = "ws"
	}
	path := u.EscapedPath()
	out := fmt.Sprintf("%s://%s/t/%s/%s/%s%s", localScheme, p.addr, p.secret, scheme, u.Host, path)
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out
}

func setProxyCORS(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if !isAllowedProxyOrigin(origin) {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Access-Control-Max-Age", "600")
}

func (p *tlsProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	setProxyCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Expected path: /t/<secret>/<scheme>/<targetHostPort>/<rest...>
	// Use EscapedPath so %2F inside path segments is preserved.
	rawPath := r.URL.EscapedPath()
	trimmed := strings.TrimPrefix(rawPath, "/t/")
	if trimmed == rawPath {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	parts := strings.SplitN(trimmed, "/", 4)
	if len(parts) < 3 {
		http.Error(w, "bad proxy path", http.StatusBadRequest)
		return
	}
	tok, scheme, targetHostPort := parts[0], strings.ToLower(parts[1]), parts[2]
	restEscaped := "/"
	if len(parts) == 4 && parts[3] != "" {
		restEscaped = "/" + parts[3]
	}
	restDecoded, uerr := url.PathUnescape(restEscaped)
	if uerr != nil {
		http.Error(w, "bad proxy path encoding", http.StatusBadRequest)
		return
	}

	if subtle.ConstantTimeCompare([]byte(tok), []byte(p.secret)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if scheme != "https" && scheme != "wss" {
		http.Error(w, "unsupported scheme", http.StatusForbidden)
		return
	}
	parsedTarget, err := url.Parse(scheme + "://" + targetHostPort)
	if err != nil || parsedTarget.Host == "" {
		http.Error(w, "invalid target host", http.StatusBadRequest)
		return
	}
	hostname := strings.ToLower(parsedTarget.Hostname())
	if hostname == "" || p.isTrusted == nil || !p.isTrusted(hostname) {
		http.Error(w, "host not trusted", http.StatusForbidden)
		return
	}

	if websocket.IsWebSocketUpgrade(r) {
		p.proxyWebSocket(w, r, parsedTarget.Host, restEscaped)
		return
	}

	target := &url.URL{
		Scheme: "https",
		Host:   parsedTarget.Host,
	}
	rp := &httputil.ReverseProxy{
		Transport: p.transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.URL.Path = restDecoded
			if restEscaped != restDecoded {
				pr.Out.URL.RawPath = restEscaped
			} else {
				pr.Out.URL.RawPath = ""
			}
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = parsedTarget.Host
		},
		ModifyResponse: func(resp *http.Response) error {
			// Drop upstream CORS headers so browser never sees duplicate Access-Control-Allow-Origin.
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Del("Access-Control-Allow-Methods")
			resp.Header.Del("Access-Control-Allow-Headers")
			resp.Header.Del("Access-Control-Max-Age")
			resp.Header.Del("Vary")
			return nil
		},
	}
	rp.ServeHTTP(w, r)
}

func (p *tlsProxy) proxyWebSocket(w http.ResponseWriter, r *http.Request, hostPort, restEscaped string) {
	clientConn, err := p.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer clientConn.Close()
	clientConn.SetReadLimit(maxWSMessageBytes)

	upstreamURL := "wss://" + hostPort + restEscaped
	if r.URL.RawQuery != "" {
		upstreamURL += "?" + r.URL.RawQuery
	}
	hdr := http.Header{}
	hdr.Set("Origin", "http://wails.localhost")
	upstreamConn, _, err := p.dialer.Dial(upstreamURL, hdr)
	if err != nil {
		_ = clientConn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "upstream dial failed"), time.Now().Add(time.Second))
		return
	}
	defer upstreamConn.Close()
	upstreamConn.SetReadLimit(maxWSMessageBytes)

	done := make(chan struct{}, 2)
	pump := func(dst, src *websocket.Conn) {
		defer func() { done <- struct{}{} }()
		bufPtr := wsCopyBufPool.Get().(*[]byte)
		defer wsCopyBufPool.Put(bufPtr)
		for {
			mt, reader, rerr := src.NextReader()
			if rerr != nil {
				return
			}
			writer, werr := dst.NextWriter(mt)
			if werr != nil {
				return
			}
			_, cerr := io.CopyBuffer(writer, reader, *bufPtr)
			wcloseErr := writer.Close()
			if cerr != nil || wcloseErr != nil {
				return
			}
		}
	}
	go pump(upstreamConn, clientConn)
	go pump(clientConn, upstreamConn)
	<-done
}
