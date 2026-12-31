//go:build windows

package main

import (
	"context"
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
	mu         sync.RWMutex
	trustedTLS map[string]bool
}

func NewApp() *App {
	return &App{
		host:       newHostManager(),
		hotkeys:    newHotkeyController(),
		trustedTLS: make(map[string]bool),
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.tray = startTrayIcon("PlumeDesk", func() {
		runtime.WindowShow(a.ctx)
		runtime.WindowUnminimise(a.ctx)
	}, func() {
		a.hotkeys.SetEnabled(false)
		_, _ = a.host.Stop()
		runtime.Quit(a.ctx)
	})
}

func (a *App) shutdown(ctx context.Context) {
	if a.hotkeys != nil {
		a.hotkeys.SetEnabled(false)
	}
	if a.host != nil {
		_, _ = a.host.Stop()
	}
	if a.tray != nil {
		a.tray.Stop()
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
	if a.hotkeys != nil {
		a.hotkeys.SetEnabled(false)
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
	a.mu.Lock()
	defer a.mu.Unlock()
	if allow {
		a.trustedTLS[host] = true
	} else {
		delete(a.trustedTLS, host)
	}
}

func (a *App) OpenExternal(url string) {
	if a.ctx != nil && url != "" {
		runtime.BrowserOpenURL(a.ctx, url)
	}
}
