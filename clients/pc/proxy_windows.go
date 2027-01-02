//go:build windows

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	xproxy "golang.org/x/net/proxy"
	"golang.org/x/sys/windows/registry"
)

const proxySettingsCacheTTL = 3 * time.Second

type winProxySettings struct {
	Enabled  bool
	Server   string
	Override string
}

var (
	proxyCacheMu       sync.Mutex
	proxyCacheAt       time.Time
	proxyCacheSettings winProxySettings

	socksDialerCacheMu sync.Mutex
	socksDialerCache   = make(map[string]xproxy.Dialer)
)

func readWindowsProxySettingsUncached() winProxySettings {
	k, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return winProxySettings{}
	}
	defer k.Close()

	en, _, _ := k.GetIntegerValue("ProxyEnable")
	if en == 0 {
		return winProxySettings{}
	}
	srv, _, _ := k.GetStringValue("ProxyServer")
	ovr, _, _ := k.GetStringValue("ProxyOverride")
	return winProxySettings{
		Enabled:  strings.TrimSpace(srv) != "",
		Server:   strings.TrimSpace(srv),
		Override: strings.TrimSpace(ovr),
	}
}

func readWindowsProxySettings() winProxySettings {
	proxyCacheMu.Lock()
	if !proxyCacheAt.IsZero() && time.Since(proxyCacheAt) < proxySettingsCacheTTL {
		s := proxyCacheSettings
		proxyCacheMu.Unlock()
		return s
	}
	proxyCacheMu.Unlock()

	s := readWindowsProxySettingsUncached()

	proxyCacheMu.Lock()
	proxyCacheSettings = s
	proxyCacheAt = time.Now()
	proxyCacheMu.Unlock()
	return s
}

func parseProxyServerValue(raw, scheme string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme == "wss" {
		scheme = "https"
	} else if scheme == "ws" {
		scheme = "http"
	}
	if !strings.Contains(s, "=") {
		if strings.Contains(s, "://") {
			return s
		}
		return "http://" + s
	}
	parts := strings.Split(s, ";")
	kv := make(map[string]string, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(p[:eq]))
		v := strings.TrimSpace(p[eq+1:])
		if v != "" {
			kv[k] = v
		}
	}
	pick := func(key string) string {
		v := kv[key]
		if v == "" {
			return ""
		}
		if strings.Contains(v, "://") {
			return v
		}
		if key == "socks" {
			return "socks5://" + v
		}
		return "http://" + v
	}
	if scheme == "https" {
		if v := pick("https"); v != "" {
			return v
		}
	}
	if v := pick("http"); v != "" {
		return v
	}
	if v := pick("socks"); v != "" {
		return v
	}
	return ""
}

func wildcardMatch(pattern, s string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	s = strings.ToLower(strings.TrimSpace(s))
	if pattern == "" {
		return false
	}
	if pattern == "*" {
		return true
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return s == pattern
	}
	pos := 0
	for i, part := range parts {
		if part == "" {
			continue
		}
		idx := strings.Index(s[pos:], part)
		if idx < 0 {
			return false
		}
		if i == 0 && idx != 0 {
			return false
		}
		pos += idx + len(part)
	}
	if last := parts[len(parts)-1]; last != "" && !strings.HasSuffix(s, last) {
		return false
	}
	return true
}

func isLoopbackOrPrivateHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || h == "wails.localhost" || strings.HasSuffix(h, ".local") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func shouldBypassProxy(host, override string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if isLoopbackOrPrivateHost(h) {
		return true
	}
	if strings.TrimSpace(override) == "" {
		return false
	}
	for _, rawRule := range strings.Split(override, ";") {
		rule := strings.ToLower(strings.TrimSpace(rawRule))
		if rule == "" {
			continue
		}
		if rule == "<local>" {
			if !strings.Contains(h, ".") {
				return true
			}
			continue
		}
		if wildcardMatch(rule, h) {
			return true
		}
	}
	return false
}

func windowsSystemProxyURLFrom(reqURL *url.URL, settings winProxySettings) (*url.URL, error) {
	if reqURL == nil {
		return nil, nil
	}
	host := reqURL.Hostname()
	if isLoopbackOrPrivateHost(host) {
		return nil, nil
	}
	if envURL, err := http.ProxyFromEnvironment(&http.Request{URL: reqURL}); err == nil && envURL != nil {
		return envURL, nil
	}
	if !settings.Enabled {
		return nil, nil
	}
	if shouldBypassProxy(host, settings.Override) {
		return nil, nil
	}
	raw := parseProxyServerValue(settings.Server, reqURL.Scheme)
	if raw == "" {
		return nil, nil
	}
	return url.Parse(raw)
}

func windowsSystemProxyURL(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	return windowsSystemProxyURLFrom(req.URL, readWindowsProxySettings())
}

// windowsHTTPProxyURL returns the HTTP/HTTPS proxy URL, returning nil for Windows system SOCKS5
// proxies because newProxyAwareDialContext handles SOCKS5 routing dynamically via ContextDialer.
func windowsHTTPProxyURL(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	pu, err := windowsSystemProxyURLFrom(req.URL, readWindowsProxySettings())
	if err != nil || pu == nil {
		return nil, err
	}
	if !hasEnvProxy() && strings.HasPrefix(strings.ToLower(pu.Scheme), "socks") {
		return nil, nil
	}
	return pu, nil
}

func hasEnvProxy() bool {
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return true
		}
	}
	return false
}

// isVPNOrProxyActive reports whether an env proxy, Windows system proxy, or active virtual VPN NIC exists.
func isVPNOrProxyActive() bool {
	if hasEnvProxy() {
		return true
	}
	if readWindowsProxySettings().Enabled {
		return true
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	keywords := []string{"wintun", "clash", "mihomo", "wireguard", "tailscale", "zerotier", "tun", "tap", "vpn"}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lname := strings.ToLower(iface.Name)
		matched := false
		for _, kw := range keywords {
			if strings.Contains(lname, kw) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil || len(addrs) == 0 {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && !ipNet.IP.IsLoopback() && !ipNet.IP.IsLinkLocalUnicast() {
				return true
			}
		}
	}
	return false
}

func getOrCreateSOCKSDialer(pu *url.URL, baseDialer *net.Dialer) (xproxy.Dialer, error) {
	key := pu.String()
	socksDialerCacheMu.Lock()
	if sd, ok := socksDialerCache[key]; ok {
		socksDialerCacheMu.Unlock()
		return sd, nil
	}
	socksDialerCacheMu.Unlock()

	var auth *xproxy.Auth
	if pu.User != nil {
		pw, _ := pu.User.Password()
		auth = &xproxy.Auth{User: pu.User.Username(), Password: pw}
	}
	sd, err := xproxy.SOCKS5("tcp", pu.Host, auth, baseDialer)
	if err != nil {
		return nil, err
	}
	socksDialerCacheMu.Lock()
	if len(socksDialerCache) > 8 {
		clear(socksDialerCache)
	}
	socksDialerCache[key] = sd
	socksDialerCacheMu.Unlock()
	return sd, nil
}

func newProxyAwareDialContext(baseDialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !hasEnvProxy() {
			settings := readWindowsProxySettings()
			if settings.Enabled {
				if raw := parseProxyServerValue(settings.Server, "https"); strings.HasPrefix(strings.ToLower(raw), "socks") {
					host, _, err := net.SplitHostPort(addr)
					if err != nil {
						host = addr
					}
					if !shouldBypassProxy(host, settings.Override) {
						if pu, perr := url.Parse(raw); perr == nil && pu.Host != "" {
							if sd, serr := getOrCreateSOCKSDialer(pu, baseDialer); serr == nil {
								if cd, ok := sd.(xproxy.ContextDialer); ok {
									return cd.DialContext(ctx, network, addr)
								}
								return sd.Dial(network, addr)
							}
						}
					}
				}
			}
		}
		return baseDialer.DialContext(ctx, network, addr)
	}
}

func newProxyAwareTransport(tlsCfg *tls.Config) *http.Transport {
	baseDialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Transport{
		TLSClientConfig:     tlsCfg,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		Proxy:               windowsHTTPProxyURL,
		DialContext:         newProxyAwareDialContext(baseDialer),
	}
}

func newProxyAwareHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: newProxyAwareTransport(&tls.Config{MinVersion: tls.VersionTLS12}),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 6 {
				return errors.New("重定向次数过多")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("禁止从 HTTPS 降级至非加密协议")
			}
			return nil
		},
	}
}

func newDirectHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			IdleConnTimeout:     30 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 6 {
				return errors.New("重定向次数过多")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("禁止从 HTTPS 降级至非加密协议")
			}
			return nil
		},
	}
}
