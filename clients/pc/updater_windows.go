//go:build windows

package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

const (
	maxUpdateArchiveBytes int64 = 512 << 20 // 512 MiB
	maxManifestBytes      int64 = 4 << 20
)

// ManifestFetchResult returns the raw update-manifest.json text and the winning source URL.
type ManifestFetchResult struct {
	Body    string `json:"body"`
	UsedURL string `json:"usedUrl"`
}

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

func fetchManifestSingle(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	if err := validateHTTPSURL(rawURL); err != nil {
		return "", err
	}
	reqURL := strings.TrimSpace(rawURL)
	if strings.Contains(reqURL, "?") {
		reqURL += fmt.Sprintf("&t=%d", time.Now().Unix())
	} else {
		reqURL += fmt.Sprintf("?t=%d", time.Now().Unix())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "PlumeDesk-Updater")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
	if err != nil {
		return "", err
	}
	var chk map[string]any
	if err := json.Unmarshal(body, &chk); err != nil || strings.TrimSpace(fmt.Sprint(chk["version"])) == "" || chk["version"] == nil {
		return "", errors.New("更新清单 JSON 格式无效")
	}
	return string(body), nil
}

func raceFetchManifestWithClient(parent context.Context, client *http.Client, urls []string) (ManifestFetchResult, error) {
	if len(urls) == 0 {
		return ManifestFetchResult{}, errors.New("未提供更新清单地址")
	}
	// Race first 2 distinct URLs in parallel for fast response across both VPN and mainland networks.
	raceCount := len(urls)
	if raceCount > 2 {
		raceCount = 2
	}
	type raceRes struct {
		body string
		url  string
		err  error
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	ch := make(chan raceRes, raceCount)
	for i := 0; i < raceCount; i++ {
		u := urls[i]
		go func() {
			b, err := fetchManifestSingle(ctx, client, u)
			ch <- raceRes{body: b, url: u, err: err}
		}()
	}
	var lastErr error
	for i := 0; i < raceCount; i++ {
		r := <-ch
		if r.err == nil {
			cancel()
			return ManifestFetchResult{Body: r.body, UsedURL: r.url}, nil
		}
		lastErr = r.err
	}
	for i := raceCount; i < len(urls); i++ {
		b, err := fetchManifestSingle(parent, client, urls[i])
		if err == nil {
			return ManifestFetchResult{Body: b, UsedURL: urls[i]}, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("无法拉取更新清单")
	}
	return ManifestFetchResult{}, lastErr
}

func fetchUpdateManifest(urls []string, vpnActive bool, proxyClient, directClient *http.Client) (ManifestFetchResult, error) {
	clean := make([]string, 0, len(urls))
	seen := make(map[string]bool)
	directURLs := make([]string, 0, 1)
	mirrorURLs := make([]string, 0, len(urls))
	for _, raw := range urls {
		u := strings.TrimSpace(raw)
		if u == "" || seen[u] {
			continue
		}
		if err := validateHTTPSURL(u); err != nil {
			continue
		}
		seen[u] = true
		if strings.HasPrefix(strings.ToLower(u), "https://github.com/") {
			directURLs = append(directURLs, u)
		} else {
			mirrorURLs = append(mirrorURLs, u)
		}
	}
	if vpnActive {
		clean = append(clean, directURLs...)
		clean = append(clean, mirrorURLs...)
	} else {
		if len(mirrorURLs) > 0 {
			clean = append(clean, mirrorURLs[0])
		}
		clean = append(clean, directURLs...)
		if len(mirrorURLs) > 1 {
			clean = append(clean, mirrorURLs[1:]...)
		}
	}
	if len(clean) == 0 {
		return ManifestFetchResult{}, errors.New("没有有效的 HTTPS 更新清单地址")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := raceFetchManifestWithClient(ctx, proxyClient, clean)
	if err == nil {
		return res, nil
	}
	// If proxy failed (e.g. stale system proxy left behind after closing VPN), retry direct.
	if directClient != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer dcancel()
		if dres, derr := raceFetchManifestWithClient(dctx, directClient, clean); derr == nil {
			return dres, nil
		}
	}
	return ManifestFetchResult{}, err
}

func downloadWithFallback(client *http.Client, urls []string, zipPath, expectedSHA string, ctx context.Context) (string, error) {
	var lastErr error
	for _, rawURL := range urls {
		u := strings.TrimSpace(rawURL)
		if u == "" {
			continue
		}
		if err := validateHTTPSURL(u); err != nil {
			lastErr = err
			continue
		}
		resp, err := client.Get(u)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			lastErr = fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
			continue
		}
		out, err := os.Create(zipPath)
		if err != nil {
			_ = resp.Body.Close()
			return "", err
		}
		h := sha256.New()
		total := resp.ContentLength
		var written int64
		lastPct := -1
		buf := make([]byte, 64*1024)
		limitedBody := io.LimitReader(resp.Body, maxUpdateArchiveBytes+1)
		var copyErr error
		for {
			n, rerr := limitedBody.Read(buf)
			if n > 0 {
				written += int64(n)
				if written > maxUpdateArchiveBytes {
					copyErr = errors.New("更新包体积超出限制")
					break
				}
				if _, werr := out.Write(buf[:n]); werr != nil {
					copyErr = werr
					break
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
				copyErr = rerr
				break
			}
		}
		_ = resp.Body.Close()
		cerr := out.Close()
		if copyErr != nil {
			_ = os.Remove(zipPath)
			lastErr = copyErr
			continue
		}
		if cerr != nil {
			_ = os.Remove(zipPath)
			return "", cerr
		}
		actualSHA := hex.EncodeToString(h.Sum(nil))
		if actualSHA != expectedSHA {
			_ = os.Remove(zipPath)
			lastErr = fmt.Errorf("SHA-256 校验失败: got %s, want %s", actualSHA, expectedSHA)
			continue
		}
		return u, nil
	}
	if lastErr == nil {
		lastErr = errors.New("所有更新下载源均失败")
	}
	return "", lastErr
}

func downloadAndApplyUpdate(ctx context.Context, host *hostManager, rawURL, expectedSHA string) error {
	return downloadAndApplyUpdateCandidates(ctx, host, []string{rawURL}, expectedSHA)
}

func downloadAndApplyUpdateCandidates(ctx context.Context, host *hostManager, urls []string, expectedSHA string) error {
	if !updateRunning.CompareAndSwap(false, true) {
		return fmt.Errorf("正在执行更新，请勿重复操作")
	}
	defer updateRunning.Store(false)

	if len(urls) == 0 {
		err := fmt.Errorf("未提供更新包下载地址")
		emitProgress(ctx, "error", 0, err.Error())
		return err
	}
	validURLs := make([]string, 0, len(urls))
	for _, u := range urls {
		if err := validateHTTPSURL(u); err == nil {
			validURLs = append(validURLs, strings.TrimSpace(u))
		}
	}
	if len(validURLs) == 0 {
		err := fmt.Errorf("更新包下载地址必须为有效的 HTTPS URL")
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

	proxyClient := newProxyAwareHTTPClient(5 * time.Minute)
	directClient := newDirectHTTPClient(5 * time.Minute)
	if _, err = downloadWithFallback(proxyClient, validURLs, zipPath, exp, ctx); err != nil {
		// Retry direct in case a stale system proxy caused download failures.
		if _, derr := downloadWithFallback(directClient, validURLs, zipPath, exp, ctx); derr != nil {
			emitProgress(ctx, "error", 0, "下载失败: "+err.Error())
			return err
		}
	}

	emitProgress(ctx, "verifying", 92, "正在校验 SHA-256...")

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
  explorer.exe "%PLUME_EXE_PATH%"
) else (
  start "" "%PLUME_EXE_PATH%"
)
cd /d "%TEMP%"
start "" /b cmd /c "timeout /t 2 /nobreak >NUL & rmdir /S /Q ""%PLUME_TMP_DIR%"""
`
	if err := os.WriteFile(batPath, []byte(script), 0644); err != nil {
		return err
	}

	envVars := append(os.Environ(),
		fmt.Sprintf("PLUME_PID=%d", pid),
		"PLUME_EXTRACT_DIR="+extractDir,
		"PLUME_EXE_DIR="+exeDir,
		"PLUME_EXE_PATH="+exePath,
		"PLUME_TMP_DIR="+tmpDir,
		"PLUME_RESTART_SVC="+restartSvc,
	)

	startBatNormal := func() error {
		cmd := exec.Command("cmd.exe", "/C", batPath)
		cmd.Dir = os.TempDir()
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: createNoWindowFlag,
		}
		cmd.Env = envVars
		return cmd.Start()
	}

	if restartSvc == "1" {
		// ShellExecuteExW("runas") does not inherit custom env vars into an elevated child,
		// so write a small elevated wrapper script that sets them explicitly.
		elevBatPath := filepath.Join(tmpDir, "apply_elevated.bat")
		var b strings.Builder
		b.WriteString("@echo off\r\n")
		b.WriteString(fmt.Sprintf("set \"PLUME_PID=%d\"\r\n", pid))
		b.WriteString(fmt.Sprintf("set \"PLUME_EXTRACT_DIR=%s\"\r\n", extractDir))
		b.WriteString(fmt.Sprintf("set \"PLUME_EXE_DIR=%s\"\r\n", exeDir))
		b.WriteString(fmt.Sprintf("set \"PLUME_EXE_PATH=%s\"\r\n", exePath))
		b.WriteString(fmt.Sprintf("set \"PLUME_TMP_DIR=%s\"\r\n", tmpDir))
		b.WriteString("set \"PLUME_RESTART_SVC=1\"\r\n")
		b.WriteString(fmt.Sprintf("call \"%s\"\r\n", batPath))
		if werr := os.WriteFile(elevBatPath, []byte(b.String()), 0644); werr != nil {
			return werr
		}
		if err := shellExecuteRunAsNoWait("cmd.exe", "/C "+syscall.EscapeArg(elevBatPath)); err != nil {
			if nerr := startBatNormal(); nerr != nil {
				return nerr
			}
		}
	} else {
		if err := startBatNormal(); err != nil {
			return err
		}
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
