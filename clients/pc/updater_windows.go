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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const maxUpdateArchiveBytes int64 = 512 << 20 // 512 MiB

var updateRunning atomic.Bool

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func validateHTTPSURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return fmt.Errorf("更新包下载地址必须为有效的 HTTPS URL")
	}
	return nil
}

func emitProgress(ctx context.Context, stage string, percent int, msg string) {
	if ctx != nil {
		runtime.EventsEmit(ctx, "update:progress", map[string]any{
			"stage":   stage,
			"percent": percent,
			"message": msg,
		})
	}
}

func downloadAndApplyUpdate(ctx context.Context, host *hostManager, rawURL, expectedSHA string) error {
	if !updateRunning.CompareAndSwap(false, true) {
		return fmt.Errorf("正在执行更新，请勿重复操作")
	}
	defer updateRunning.Store(false)

	if err := validateHTTPSURL(rawURL); err != nil {
		emitProgress(ctx, "error", 0, err.Error())
		return err
	}
	exp := strings.ToLower(strings.TrimSpace(expectedSHA))
	if !isValidSHA256Hex(exp) {
		err := fmt.Errorf("更新包缺少有效的 SHA-256 校验值，已拒绝安装")
		emitProgress(ctx, "error", 0, err.Error())
		return err
	}

	tmpDir, err := os.MkdirTemp("", "plumedesk-update-*")
	if err != nil {
		return err
	}
	launched := false
	defer func() {
		if !launched {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	zipPath := filepath.Join(tmpDir, "update.zip")
	emitProgress(ctx, "downloading", 0, "正在下载更新包...")

	client := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("禁止从 HTTPS 降级至非加密协议")
			}
			return nil
		},
	}
	resp, err := client.Get(strings.TrimSpace(rawURL))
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
	limitedBody := io.LimitReader(resp.Body, maxUpdateArchiveBytes+1)
	for {
		n, rerr := limitedBody.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxUpdateArchiveBytes {
				_ = out.Close()
				err = fmt.Errorf("更新包体积超出限制")
				emitProgress(ctx, "error", 0, err.Error())
				return err
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				return werr
			}
			_, _ = h.Write(buf[:n])
			if total > 0 {
				pct := int((written * 90) / total)
				if pct > 90 {
					pct = 90
				}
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
	if err := out.Close(); err != nil {
		return err
	}

	emitProgress(ctx, "verifying", 92, "正在校验 SHA-256...")
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if actualSHA != exp {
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
	restartSvc := "0"
	if isHostServiceRunning() {
		restartSvc = "1"
	}

	batPath := filepath.Join(tmpDir, "apply.bat")
	// Pass all dynamic paths via environment variables to avoid cmd.exe quoting/injection bugs.
	script := `@echo off
setlocal EnableDelayedExpansion
chcp 65001 >nul
set /a tries=0
:wait
set /a tries+=1
if !tries! GTR 30 goto do_copy
tasklist /FI "PID eq %PLUME_PID%" 2>NUL | find /I "%PLUME_PID%" >NUL
if "!ERRORLEVEL!"=="0" (
  timeout /t 1 /nobreak >NUL
  goto wait
)
:do_copy
if "%PLUME_RESTART_SVC%"=="1" (
  sc.exe stop PlumeDeskHost >NUL 2>&1
  timeout /t 2 /nobreak >NUL
)
set /a copy_tries=0
:copy_loop
set /a copy_tries+=1
xcopy /E /Y /I "%PLUME_EXTRACT_DIR%\*" "%PLUME_EXE_DIR%\" >NUL
if not "!ERRORLEVEL!"=="0" (
  if !copy_tries! LSS 5 (
    timeout /t 1 /nobreak >NUL
    goto copy_loop
  )
)
if "%PLUME_RESTART_SVC%"=="1" (
  sc.exe start PlumeDeskHost >NUL 2>&1
)
start "" "%PLUME_EXE_PATH%"
cd /d "%TEMP%"
start "" /b cmd /c "timeout /t 2 /nobreak >NUL & rmdir /S /Q ""%PLUME_TMP_DIR%"""
`
	if err := os.WriteFile(batPath, []byte(script), 0644); err != nil {
		return err
	}

	cmd := exec.Command("cmd.exe", "/C", batPath)
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("PLUME_PID=%d", pid),
		"PLUME_EXTRACT_DIR="+extractDir,
		"PLUME_EXE_DIR="+exeDir,
		"PLUME_EXE_PATH="+exePath,
		"PLUME_TMP_DIR="+tmpDir,
		"PLUME_RESTART_SVC="+restartSvc,
	)
	if err := cmd.Start(); err != nil {
		return err
	}
	launched = true
	emitProgress(ctx, "done", 100, "正在重启至新版本...")
	if ctx != nil {
		runtime.Quit(ctx)
	}
	go func() {
		time.Sleep(3 * time.Second)
		os.Exit(0)
	}()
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
	var totalWritten int64
	for _, f := range r.File {
		target := filepath.Join(dst, f.Name)
		cleanTarget := filepath.Clean(target)
		if !strings.HasPrefix(cleanTarget+string(os.PathSeparator), cleanDst) && cleanTarget != filepath.Clean(dst) {
			return fmt.Errorf("illegal zip path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(cleanTarget, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(cleanTarget), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		perm := os.FileMode(0644)
		if strings.HasSuffix(strings.ToLower(cleanTarget), ".exe") || strings.HasSuffix(strings.ToLower(cleanTarget), ".dll") {
			perm = 0755
		}
		out, err := os.OpenFile(cleanTarget, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
		if err != nil {
			_ = rc.Close()
			return err
		}
		remaining := maxUpdateArchiveBytes - totalWritten
		if remaining < 0 {
			_ = rc.Close()
			_ = out.Close()
			return fmt.Errorf("更新包解压体积超出限制")
		}
		n, err := io.Copy(out, io.LimitReader(rc, remaining+1))
		totalWritten += n
		_ = rc.Close()
		cerr := out.Close()
		if err != nil {
			return err
		}
		if cerr != nil {
			return cerr
		}
		if totalWritten > maxUpdateArchiveBytes {
			return fmt.Errorf("更新包解压体积超出限制")
		}
	}
	return nil
}
