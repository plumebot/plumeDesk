//go:build windows

package host

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// WindowsSystemProxyURL resolves the proxy URL for outbound host signaling connections
// from environment variables or Windows Internet Settings, always bypassing loopback/LAN hosts.
func WindowsSystemProxyURL(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	host := strings.ToLower(strings.TrimSpace(req.URL.Hostname()))
	if isLocalOrPrivateHost(host) {
		return nil, nil
	}
	if envURL, err := http.ProxyFromEnvironment(req); err == nil && envURL != nil {
		return envURL, nil
	}
	k, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return nil, nil
	}
	defer k.Close()

	en, _, _ := k.GetIntegerValue("ProxyEnable")
	if en == 0 {
		return nil, nil
	}
	srv, _, _ := k.GetStringValue("ProxyServer")
	ovr, _, _ := k.GetStringValue("ProxyOverride")
	if bypassProxyHost(host, ovr) {
		return nil, nil
	}
	raw := pickProxyForScheme(srv, req.URL.Scheme)
	if raw == "" {
		return nil, nil
	}
	return url.Parse(raw)
}

func isLocalOrPrivateHost(h string) bool {
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".local") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func bypassProxyHost(host, override string) bool {
	for _, rawRule := range strings.Split(override, ";") {
		rule := strings.ToLower(strings.TrimSpace(rawRule))
		if rule == "" {
			continue
		}
		if rule == "<local>" && !strings.Contains(host, ".") {
			return true
		}
		if rule == "*" || rule == host {
			return true
		}
		if strings.HasPrefix(rule, "*") && strings.HasSuffix(host, rule[1:]) {
			return true
		}
		if strings.HasSuffix(rule, "*") && strings.HasPrefix(host, rule[:len(rule)-1]) {
			return true
		}
	}
	return false
}

func pickProxyForScheme(raw, scheme string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	scheme = strings.ToLower(scheme)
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
	kv := make(map[string]string)
	for _, p := range strings.Split(s, ";") {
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
	for _, k := range []string{scheme, "https", "http"} {
		if v := kv[k]; v != "" {
			if strings.Contains(v, "://") {
				return v
			}
			return "http://" + v
		}
	}
	return ""
}
