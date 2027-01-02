//go:build windows

package main

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// LocalHostStatus mirrors frontend/src/bridge/native.ts LocalHostStatus.
type LocalHostStatus struct {
	Running          bool   `json:"running"`
	ServiceInstalled bool   `json:"serviceInstalled"`
	ServiceRunning   bool   `json:"serviceRunning"`
	PID              int    `json:"pid"`
	LastLog          string `json:"lastLog"`
	ServerURL        string `json:"serverUrl"`
	DeviceName       string `json:"deviceName"`
	Error            string `json:"error,omitempty"`
}

type trayHostContext struct {
	serverURL  string
	hostToken  string
	deviceName string
	insecure   bool
}

// App exposes native desktop capabilities to the shared Vue frontend.
type App struct {
	ctx           context.Context
	host          *hostManager
	tray          *trayController
	hotkeys       *hotkeyController
	fgWatch       *foregroundWatcher
	proxy         *tlsProxy
	quitting      bool
	windowVisible bool
	trayCtx       trayHostContext
	mu            sync.RWMutex
	trustedTLS    map[string]bool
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

func (a *App) showWindow() {
	if a.ctx == nil {
		return
	}
	a.mu.Lock()
	a.windowVisible = true
	a.mu.Unlock()
	runtime.WindowShow(a.ctx)
	runtime.WindowUnminimise(a.ctx)
}

func (a *App) hideWindow() {
	if a.ctx == nil {
		return
	}
	a.mu.Lock()
	a.windowVisible = false
	a.mu.Unlock()
	runtime.WindowHide(a.ctx)
}

func (a *App) updateTrayTooltip() {
	a.mu.RLock()
	tr := a.tray
	a.mu.RUnlock()
	if tr == nil || a.host == nil {
		return
	}
	st := a.host.Status()
	if st.ServiceRunning {
		tr.UpdateTooltip("PlumeDesk - 被控运行中 (服务)")
	} else if st.Running {
		tr.UpdateTooltip("PlumeDesk - 被控运行中")
	} else {
		tr.UpdateTooltip("PlumeDesk")
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.mu.Lock()
	a.windowVisible = true
	a.mu.Unlock()
	a.host.SetStatusHandler(func(st LocalHostStatus) {
		a.updateTrayTooltip()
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
	go func() {
		fg := startForegroundWatcher(func(fg bool) {
			if a.ctx != nil {
				runtime.EventsEmit(a.ctx, "window:foreground", fg)
			}
		})
		a.mu.Lock()
		if a.quitting {
			a.mu.Unlock()
			if fg != nil {
				fg.Close()
			}
			return
		}
		a.fgWatch = fg
		a.mu.Unlock()
	}()
	go func() {
		tr := startTrayIcon("PlumeDesk", trayCallbacks{
			OnShow: a.showWindow,
			OnHide: a.hideWindow,
			OnToggleHost: func() {
				if a.host.Status().Running {
					_, _ = a.host.Stop()
					return
				}
				a.mu.RLock()
				tc := a.trayCtx
				a.mu.RUnlock()
				if tc.serverURL == "" || tc.hostToken == "" {
					a.showWindow()
					if a.ctx != nil {
						runtime.EventsEmit(a.ctx, "tray:action", "open-devices")
					}
					return
				}
				_, _ = a.host.Start(tc.serverURL, tc.hostToken, tc.deviceName, tc.insecure)
			},
			OnToggleService: func() {
				if a.host.Status().ServiceInstalled {
					_, _ = a.host.UninstallService()
					return
				}
				a.mu.RLock()
				tc := a.trayCtx
				a.mu.RUnlock()
				if tc.serverURL == "" || tc.hostToken == "" {
					a.showWindow()
					if a.ctx != nil {
						runtime.EventsEmit(a.ctx, "tray:action", "open-devices")
					}
					return
				}
				_, _ = a.host.InstallService(tc.serverURL, tc.hostToken, tc.deviceName, tc.insecure)
			},
			OnToggleAutoRun: func() {
				cur := getAutoStartEnabled()
				setAutoStartEnabled(!cur)
			},
			OnCheckUpdate: func() {
				a.showWindow()
				if a.ctx != nil {
					runtime.EventsEmit(a.ctx, "tray:action", "check-update")
				}
			},
			OnOpenSettings: func() {
				a.showWindow()
				if a.ctx != nil {
					runtime.EventsEmit(a.ctx, "tray:action", "open-settings")
				}
			},
			OnExit: a.WindowQuit,
			GetState: func() trayMenuState {
				st := a.host.Status()
				a.mu.RLock()
				vis := a.windowVisible
				a.mu.RUnlock()
				return trayMenuState{
					Version:          Version,
					WindowVisible:    vis,
					HostRunning:      st.Running,
					ServiceInstalled: st.ServiceInstalled,
					ServiceRunning:   st.ServiceRunning,
					AutoStartEnabled: getAutoStartEnabled(),
				}
			},
		})
		a.mu.Lock()
		if a.quitting {
			a.mu.Unlock()
			if tr != nil {
				tr.Stop()
			}
			return
		}
		a.tray = tr
		a.mu.Unlock()
		a.updateTrayTooltip()
	}()
}

func (a *App) beforeClose(ctx context.Context) bool {
	a.mu.RLock()
	q := a.quitting
	a.mu.RUnlock()
	if q {
		return false
	}
	if a.host != nil && a.host.Status().Running {
		a.hideWindow()
		return true
	}
	return false
}

func (a *App) shutdown(ctx context.Context) {
	a.mu.Lock()
	a.quitting = true
	fg := a.fgWatch
	tr := a.tray
	a.fgWatch = nil
	a.tray = nil
	a.mu.Unlock()
	if fg != nil {
		fg.Close()
	}
	if a.hotkeys != nil {
		a.hotkeys.Close()
	}
	if a.host != nil {
		_, _ = a.host.Stop()
	}
	if tr != nil {
		tr.Stop()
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

func (a *App) WindowSetSizeMode(mode string) {
	if a.ctx == nil {
		return
	}
	if runtime.WindowIsMaximised(a.ctx) {
		runtime.WindowUnmaximise(a.ctx)
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "small":
		runtime.WindowSetSize(a.ctx, 420, 680)
	default:
		runtime.WindowSetSize(a.ctx, 1180, 740)
		runtime.WindowCenter(a.ctx)
	}
}

func (a *App) WindowHideToTray() {
	a.hideWindow()
}

func (a *App) SyncTrayContext(serverURL, hostToken, deviceName string, insecure bool) {
	a.mu.Lock()
	a.trayCtx = trayHostContext{
		serverURL:  strings.TrimSpace(serverURL),
		hostToken:  strings.TrimSpace(hostToken),
		deviceName: strings.TrimSpace(deviceName),
		insecure:   insecure,
	}
	a.mu.Unlock()
}

func (a *App) WindowQuit() {
	a.mu.Lock()
	a.quitting = true
	fg := a.fgWatch
	a.fgWatch = nil
	a.mu.Unlock()
	if fg != nil {
		fg.Close()
	}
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

func (a *App) IsWindowForeground() bool {
	return isOwnWindowForeground()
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

func (a *App) GetLocalPrivacyConfig() LocalPrivacyConfig {
	return readLocalPrivacyConfig()
}

func (a *App) SetLocalPrivacyConfig(mode, fit string) (LocalPrivacyConfig, error) {
	return writeLocalPrivacyConfig(mode, fit)
}

func (a *App) SaveLocalPrivacyImage(base64Data, fit string) (LocalPrivacyConfig, error) {
	return saveLocalPrivacyImageB64(base64Data, fit)
}

func (a *App) ClearLocalPrivacyImage() (LocalPrivacyConfig, error) {
	return clearLocalPrivacyImage()
}

func (a *App) DownloadAndApplyUpdate(url, sha256Hex string) error {
	return downloadAndApplyUpdate(a.ctx, a.host, url, sha256Hex)
}

func (a *App) DownloadAndApplyUpdateCandidates(urls []string, sha256Hex string) error {
	return downloadAndApplyUpdateCandidates(a.ctx, a.host, urls, sha256Hex)
}

func (a *App) FetchUpdateManifest(urls []string) (ManifestFetchResult, error) {
	return fetchUpdateManifest(
		urls,
		isVPNOrProxyActive(),
		newProxyAwareHTTPClient(10*time.Second),
		newDirectHTTPClient(10*time.Second),
	)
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
