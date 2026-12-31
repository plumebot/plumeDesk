//go:build windows

package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func emitProgress(ctx context.Context, stage string, percent int, msg string) {
	if ctx != nil {
		runtime.EventsEmit(ctx, "update:progress", map[string]any{
			"stage":   stage,
			"percent": percent,
			"message": msg,
		})
	}
}

func downloadAndApplyUpdate(ctx context.Context, host *hostManager, url, expectedSHA string) error {
	if strings.TrimSpace(url) == "" {
		return fmt.Errorf("更新包下载地址为空")
	}
	tmpDir, err := os.MkdirTemp("", "plumedesk-update-*")
	if err != nil {
		return err
	}
	zipPath := filepath.Join(tmpDir, "update.zip")
	emitProgress(ctx, "downloading", 0, "正在下载更新包...")

	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		emitProgress(ctx, "error", 0, "下载失败: "+err.Error())
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
		emitProgress(ctx, "error", 0, err.Error())
		return err
	}

	out, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	h := sha256.New()
	total := resp.ContentLength
	var written int64
	lastPct := -1
	buf := make([]byte, 64*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				return werr
			}
			_, _ = h.Write(buf[:n])
			written += int64(n)
			if total > 0 {
				pct := int((written * 90) / total)
				if pct >= lastPct+5 || pct == 90 {
					lastPct = pct
					emitProgress(ctx, "downloading", pct, "正在下载更新包...")
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Close()
			emitProgress(ctx, "error", 0, "下载中断: "+rerr.Error())
			return rerr
		}
	}
	_ = out.Close()

	emitProgress(ctx, "verifying", 92, "正在校验 SHA-256...")
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if exp := strings.ToLower(strings.TrimSpace(expectedSHA)); exp != "" && actualSHA != exp {
		err = fmt.Errorf("SHA-256 校验失败: got %s, want %s", actualSHA, exp)
		emitProgress(ctx, "error", 0, err.Error())
		return err
	}

	extractDir := filepath.Join(tmpDir, "extract")
	if err := unzipDir(zipPath, extractDir); err != nil {
		emitProgress(ctx, "error", 0, "解压更新包失败: "+err.Error())
		return err
	}

	emitProgress(ctx, "applying", 96, "正在应用更新并重启...")
	if host != nil {
		_, _ = host.Stop()
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exeDir := filepath.Dir(exePath)
	pid := os.Getpid()
	batPath := filepath.Join(tmpDir, "apply.bat")
	script := fmt.Sprintf(`@echo off
chcp 65001 >nul
:wait
tasklist /FI "PID eq %d" 2>NUL | find /I "%d" >NUL
if "%%ERRORLEVEL%%"=="0" (
  timeout /t 1 /nobreak >NUL
  goto wait
)
xcopy /E /Y /I "%s\*" "%s\" >NUL
start "" "%s"
rmdir /S /Q "%s"
`, pid, pid, extractDir, exeDir, exePath, tmpDir)
	if err := os.WriteFile(batPath, []byte(script), 0644); err != nil {
		return err
	}

	cmd := exec.Command("cmd.exe", "/C", batPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	emitProgress(ctx, "done", 100, "正在重启至新版本...")
	if ctx != nil {
		runtime.Quit(ctx)
	}
	os.Exit(0)
	return nil
}

func unzipDir(zipPath, dst string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}
	cleanDst := filepath.Clean(dst) + string(os.PathSeparator)
	for _, f := range r.File {
		target := filepath.Join(dst, f.Name)
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dst) {
			return fmt.Errorf("illegal zip path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, f.Mode())
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, err = io.Copy(out, rc)
		_ = rc.Close()
		_ = out.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
