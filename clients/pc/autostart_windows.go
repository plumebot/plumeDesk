//go:build windows

package main

import (
	"errors"
	"os"
	"strings"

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
	if err != nil || strings.TrimSpace(v) == "" {
		return false
	}
	exe := strings.Trim(strings.TrimSpace(v), `"`)
	fi, serr := os.Stat(exe)
	return serr == nil && !fi.IsDir()
}

func setAutoStartEnabled(enabled bool) bool {
	if !enabled {
		k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
		if err != nil {
			if errors.Is(err, registry.ErrNotExist) {
				return false
			}
			return getAutoStartEnabled()
		}
		defer k.Close()
		if err := k.DeleteValue(runValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return true
		}
		return false
	}

	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	if err := k.SetStringValue(runValueName, `"`+exe+`"`); err != nil {
		return false
	}
	return true
}
