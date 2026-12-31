//go:build windows

package main

import (
	"context"
	"net/url"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// LocalHostStatus mirrors frontend/src/bridge/native.ts LocalHostStatus.
type LocalHostStatus struct {
	Running          bool   `json:"running"`
	ServiceInstalled bool   `json:"serviceInstalled"`
	PID              int    `json:"pid"`
	LastLog          string `json:"lastLog"`
	ServerURL        string `json:"serverUrl"`
	DeviceName       string `json:"deviceName"`
	Error            string `json:"error,omitempty"`
}

// App exposes native desktop capabilities to the shared Vue frontend.
type App struct {
	ctx        context.Context
	host       *hostManager
	tray       *trayController
	hotkeys    *hotkeyController
	proxy      *tlsProxy
	quitting   bool
	mu         sync.RWMutex
	trustedTLS map[string]bool
}

func NewApp() *App {
	a := &App{
		host:       newHostManager(),
		hotkeys:    newHotkeyController(),
		trustedTLS: make(map[string]bool),
	}
	if p, err := newTLSProxy(a.isHostTrusted); err == nil {
		a.proxy = p
	}
	return a
}

func (a *App) isHostTrusted(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	a.mu.RLock()
	ok := a.trustedTLS[h]
	a.mu.RUnlock()
	return ok
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.host.SetStatusHandler(func(st LocalHostStatus) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "host:status", st)
		}
	})
	a.hotkeys.SetKeyHandler(func(code string, down bool) {
		if a.ctx != nil {
			runtime.EventsEmit(a.ctx, "hotkey:key", map[string]any{
				"code": code,
				"down": down,
			})
		}
	})
	a.tray = startTrayIcon("PlumeDesk", func() {
		runtime.WindowShow(a.ctx)
		runtime.WindowUnminimise(a.ctx)
	}, func() {
		a.WindowQuit()
	})
}

func (a *App) beforeClose(ctx context.Context) bool {
	a.mu.RLock()
	q := a.quitting
	a.mu.RUnlock()
	if q {
		return false
	}
	if a.host != nil && a.host.Status().Running {
		runtime.WindowHide(ctx)
		return true
	}
	return false
}

func (a *App) shutdown(ctx context.Context) {
	if a.hotkeys != nil {
		a.hotkeys.Close()
	}
	if a.host != nil {
		_, _ = a.host.Stop()
	}
	if a.tray != nil {
		a.tray.Stop()
	}
	if a.proxy != nil {
		a.proxy.Close()
	}
}

func (a *App) GetVersion() string {
	return Version
}

func (a *App) WindowMinimize() {
	if a.ctx != nil {
		runtime.WindowMinimise(a.ctx)
	}
}

func (a *App) WindowToggleMaximize() {
	if a.ctx != nil {
		runtime.WindowToggleMaximise(a.ctx)
	}
}

func (a *App) WindowHideToTray() {
	if a.ctx != nil {
		runtime.WindowHide(a.ctx)
	}
}

func (a *App) WindowQuit() {
	a.mu.Lock()
	a.quitting = true
	a.mu.Unlock()
	if a.hotkeys != nil {
		a.hotkeys.Close()
	}
	if a.host != nil {
		_, _ = a.host.Stop()
	}
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	}
}

func (a *App) GetHostStatus() LocalHostStatus {
	return a.host.Status()
}

func (a *App) StartLocalHost(serverURL, hostToken, deviceName string, insecure bool) (LocalHostStatus, error) {
	return a.host.Start(serverURL, hostToken, deviceName, insecure)
}

func (a *App) StopLocalHost() (LocalHostStatus, error) {
	return a.host.Stop()
}

func (a *App) InstallHostService(serverURL, hostToken, deviceName string, insecure bool) (string, error) {
	return a.host.InstallService(serverURL, hostToken, deviceName, insecure)
}

func (a *App) UninstallHostService() (string, error) {
	return a.host.UninstallService()
}

func (a *App) SetGlobalHotkeyHook(enabled bool) bool {
	return a.hotkeys.SetEnabled(enabled)
}

func (a *App) GetAutoStart() bool {
	return getAutoStartEnabled()
}

func (a *App) SetAutoStart(enabled bool) bool {
	return setAutoStartEnabled(enabled)
}

func (a *App) DownloadAndApplyUpdate(url, sha256Hex string) error {
	return downloadAndApplyUpdate(a.ctx, a.host, url, sha256Hex)
}

func (a *App) TrustCertHost(host string, allow bool) {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if allow {
		a.trustedTLS[h] = true
	} else {
		delete(a.trustedTLS, h)
	}
}

func (a *App) ResolveServerURL(rawURL string) string {
	if a.proxy == nil {
		return rawURL
	}
	return a.proxy.ResolveURL(rawURL)
}

func (a *App) OpenExternal(rawURL string) {
	if a.ctx == nil {
		return
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return
	}
	runtime.BrowserOpenURL(a.ctx, u.String())
}
