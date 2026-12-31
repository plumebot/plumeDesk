//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows/registry"
)

const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
const runValueName = "PlumeDesk"

func getAutoStartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValueName)
	return err == nil && v != ""
}

func setAutoStartEnabled(enabled bool) bool {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	if !enabled {
		_ = k.DeleteValue(runValueName)
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	if err := k.SetStringValue(runValueName, `"`+exe+`"`); err != nil {
		return false
	}
	return true
}
