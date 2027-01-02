//go:build windows

package main

import (
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "0.1.10"

func main() {
	app := NewApp()
	err := wails.Run(&options.App{
		Title:             "PlumeDesk",
		Width:             1180,
		Height:            740,
		MinWidth:          920,
		MinHeight:         620,
		Frameless:         true,
		HideWindowOnClose: false,
		BackgroundColour:  &options.RGBA{R: 9, G: 9, B: 11, A: 255},
		AssetServer: &assetserver.Options{
			Assets: loadAssetsFS(),
		},
		OnStartup:     app.startup,
		OnBeforeClose: app.beforeClose,
		OnShutdown:    app.shutdown,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "plumedesk-pc-single-instance",
			OnSecondInstanceLaunch: func(options.SecondInstanceData) {
				app.showWindow()
			},
		},
		Bind: []interface{}{
			app,
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			DisableWindowIcon:    false,
		},
	})
	if err != nil {
		log.Fatalf("[pc] wails fatal: %v", err)
	}
}
