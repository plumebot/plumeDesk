//go:build windows

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"plumedesk/internal/host"
	"plumedesk/proto"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "install":
			if err := installService(os.Args[2:]); err != nil {
				log.Fatalf("[service] %v", err)
			}
			return
		case "uninstall":
			if err := uninstallService(); err != nil {
				log.Fatalf("[service] %v", err)
			}
			return
		case "start-service":
			if err := startService(); err != nil {
				log.Fatalf("[service] %v", err)
			}
			return
		case "stop-service":
			if err := stopService(); err != nil {
				log.Fatalf("[service] %v", err)
			}
			return
		case "service":
			if err := runWindowsService(os.Args[2:]); err != nil {
				log.Fatalf("[service] %v", err)
			}
			return
		}
	}
	if isSvc, err := svc.IsWindowsService(); err == nil && isSvc {
		if err := runWindowsService(os.Args[1:]); err != nil {
			log.Fatalf("[service] %v", err)
		}
		return
	}

	dpiMode := host.SetProcessDPIAware()

	serverURL := flag.String("server", "ws://127.0.0.1:8443/ws", "Signaling WebSocket URL")
	password := flag.String("password", "", "Server access password or host token (or PLUME_PASSWORD env)")
	passwordFile := flag.String("password-file", "", "Path to file containing server access password or host token")
	fileRoot := flag.String("file-root", "", "Optional directory root to sandbox remote file transfers")
	disableFiles := flag.Bool("disable-files", false, "Disable remote file browsing and transfers")
	deviceName := flag.String("name", "", "Display name for this PC (defaults to hostname)")
	dllPath := flag.String("dll", "", "Path to plume-capture.dll (auto-detected if empty)")
	fps := flag.Int("fps", 60, "Default target FPS")
	bitrate := flag.Int("bitrate", 4000, "Default target bitrate in kbps")
	mode := flag.String("mode", proto.ModeOffice, "Initial mode: office | game")
	codec := flag.String("codec", proto.CodecH264, "Default video codec: h264 | h265")
	scale := flag.Int("scale", 0, "Target output height for proportional scaling (0=native, e.g. 1080 or 720)")
	monitor := flag.Int("monitor", 0, "Monitor index to capture (0=primary)")
	worker := flag.Bool("worker", false, "Internal flag: running as session worker spawned by Windows Service")
	insecure := flag.Bool("insecure", false, "Skip TLS verification (for self-signed LAN certs)")
	testCapture := flag.Bool("test-capture", false, "Capture and encode frames locally, print stats, and exit")
	testFrames := flag.Int("test-frames", 3, "Number of frames to capture in -test-capture mode")
	framesAlias := flag.Int("frames", 0, "Alias for -test-frames in -test-capture mode")
	testAudio := flag.Bool("test-audio", false, "Initialize WASAPI loopback + Opus encoder, probe 1s of audio, and exit")
	testGamepad := flag.Bool("test-gamepad", false, "Probe ViGEmBus virtual Xbox 360 gamepad driver and exit")
	flag.Parse()

	vx, vy, vw, vh, sysMons := host.VirtualScreenInfo()
	log.Printf("[host] dpi=%s virtual=(%d,%d %dx%d) sysMons=%d", dpiMode, vx, vy, vw, vh, sysMons)

	workerThreadLocked := false
	if *worker {
		initWorkerFileLog()
		runtime.LockOSThread()
		workerThreadLocked = true
		if err := host.SyncInputDesktop(); err != nil {
			log.Printf("[worker] SyncInputDesktop warning: %v", err)
		}
	}
	defer func() {
		if workerThreadLocked {
			host.ReleaseThreadInputDesktop()
			runtime.UnlockOSThread()
		}
	}()

	if *testGamepad {
		runGamepadSmokeTest()
		return
	}

	pw := *password
	if pw == "" && *passwordFile != "" {
		raw, rerr := os.ReadFile(*passwordFile)
		if rerr != nil {
			log.Fatalf("[host] read -password-file failed: %v", rerr)
		}
		pw = strings.TrimRight(string(raw), "\r\n")
	}
	if pw == "" {
		pw = os.Getenv("PLUME_PASSWORD")
	}

	name := *deviceName
	if name == "" {
		name, _ = os.Hostname()
		if name == "" {
			name = "Windows-PC"
		}
	}

	resolvedDLL, err := host.FindCaptureDLL(*dllPath)
	if err != nil {
		log.Fatalf("[host] %v", err)
	}
	log.Printf("[host] loading capture DLL: %s", resolvedDLL)

	if *testAudio {
		runAudioSmokeTest(resolvedDLL)
		return
	}

	hevcSupported := host.ProbeCodec(resolvedDLL, host.CodecH265)
	log.Printf("[host] HEVC (H.265) encoder supported: %v", hevcSupported)

	officeMode := int32(1)
	if *mode == proto.ModeGame {
		officeMode = 0
	}
	reqCodec := host.CodecH264
	if *codec == proto.CodecH265 {
		reqCodec = host.CodecH265
	}
	initCfg := host.CaptureConfig{
		Height:       int32(*scale),
		FPS:          int32(*fps),
		BitrateKbps:  int32(*bitrate),
		OfficeMode:   officeMode,
		MonitorIndex: int32(*monitor),
		Codec:        reqCodec,
	}

	var capturer *host.Capturer
	if *worker {
		delays := []time.Duration{time.Second, 2 * time.Second, 2 * time.Second, 3 * time.Second}
		for attempt := 0; attempt < 5; attempt++ {
			if attempt > 0 {
				time.Sleep(delays[attempt-1])
				if serr := host.SyncInputDesktop(); serr != nil {
					log.Printf("[worker] SyncInputDesktop retry warning: %v", serr)
				}
			}
			capturer, err = host.NewCapturer(resolvedDLL, initCfg)
			if err == nil {
				break
			}
			log.Printf("[worker] capture init attempt %d/5 failed: %v", attempt+1, err)
		}
	} else {
		capturer, err = host.NewCapturer(resolvedDLL, initCfg)
	}
	if err != nil {
		log.Fatalf("[host] capture init failed: %v", err)
	}
	defer capturer.Close()
	if workerThreadLocked {
		host.ReleaseThreadInputDesktop()
		runtime.UnlockOSThread()
		workerThreadLocked = false
	}

	info := capturer.Info()
	log.Printf("[host] capture ready: %dx%d (src=%dx%d, mon=%d, codec=%s) encoder=%q",
		info.Width, info.Height, info.SrcWidth, info.SrcHeight, info.MonitorIndex, info.CodecName(), info.Encoder)

	if *testCapture {
		for _, m := range capturer.Monitors() {
			log.Printf("[test-capture] monitor %d: %q %dx%d primary=%v", m.Index, m.Name, m.Width, m.Height, m.IsPrimary)
		}
		nf := *testFrames
		if *framesAlias > 0 {
			nf = *framesAlias
		}
		runCaptureSmokeTest(capturer, info.Encoder, info.Codec == host.CodecH265, nf)
		return
	}

	if pw == "" {
		log.Fatalf("[host] 未配置访问凭证：请通过 -password、-password-file 或环境变量 PLUME_PASSWORD 指定")
	}
	fileOpts := host.FileManagerOptions{
		AllowedRoot: *fileRoot,
		Disabled:    *disableFiles,
	}

	injector := host.NewInputInjector()
	defer func() {
		injector.ReleaseAllKeys()
		injector.Close()
	}()

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() {
			close(stopCh)
		})
	}
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		select {
		case <-sigCh:
			triggerStop()
		case <-stopCh:
		}
	}()
	if *worker {
		if evName := strings.TrimSpace(os.Getenv(host.WorkerStopEventEnv)); evName != "" {
			if evPtr, perr := windows.UTF16PtrFromString(evName); perr == nil {
				if h, oerr := windows.OpenEvent(windows.SYNCHRONIZE, false, evPtr); oerr == nil && h != 0 {
					go func() {
						defer windows.CloseHandle(h)
						for {
							res, _ := windows.WaitForSingleObject(h, 500)
							if res == windows.WAIT_OBJECT_0 {
								log.Printf("[worker] stop event signaled, shutting down gracefully")
								triggerStop()
								return
							}
							select {
							case <-stopCh:
								return
							default:
							}
						}
					}()
				} else {
					log.Printf("[worker] OpenEvent(%q) warning: %v", evName, oerr)
				}
			}
		}
	}

	backoff := time.Second
	for {
		select {
		case <-stopCh:
			return
		default:
		}

		onAuthOK := func() {
			backoff = time.Second
		}
		err := runSignalingLoop(*serverURL, pw, name, info, hevcSupported, *insecure, capturer, injector, initCfg, fileOpts, stopCh, onAuthOK)
		if err == nil {
			return
		}
		// Apply ±20% jitter to avoid thundering-herd reconnects.
		jitterFactor := 0.8 + rand.Float64()*0.4
		wait := time.Duration(float64(backoff) * jitterFactor)
		log.Printf("[host] signaling disconnected: %v (reconnecting in %v)", err, wait.Round(time.Millisecond))
		t := time.NewTimer(wait)
		select {
		case <-stopCh:
			t.Stop()
			return
		case <-t.C:
		}
		if backoff < 15*time.Second {
			backoff *= 2
		}
	}
}

func runAudioSmokeTest(dllPath string) {
	ac, err := host.NewAudioCapturer(dllPath, 96000)
	if err != nil {
		log.Fatalf("[test-audio] init failed: %v", err)
	}
	defer ac.Close()

	ai := ac.Info()
	log.Printf("[test-audio] ready: device=%q %dHz %dch %dbps", ai.DeviceName, ai.SampleRate, ai.Channels, ai.BitrateBps)

	buf := make([]byte, 4096)
	deadline := time.Now().Add(time.Second)
	packets := 0
	for packets < 5 && time.Now().Before(deadline) {
		n, durMs, err := ac.NextPacket(buf, 50)
		if err != nil {
			log.Fatalf("[test-audio] NextPacket error: %v", err)
		}
		if n > 0 {
			packets++
			fmt.Printf("audio packet %d: %d bytes, dur=%dms\n", packets, n, durMs)
		}
	}
	if packets == 0 {
		log.Printf("[test-audio] ok: 当前无播放声音，WASAPI+Opus 初始化就绪")
	}
}

func runGamepadSmokeTest() {
	gp := host.NewGamepadInjector()
	defer gp.Close()
	if !gp.Available() {
		log.Printf("[test-gamepad] ViGEmBus driver not detected (install ViGEmBus to enable Xbox 360 gamepad passthrough)")
		return
	}
	log.Printf("[test-gamepad] ViGEmBus detected, plugging virtual Xbox 360 controller...")
	if err := gp.Update(proto.GamepadState{Index: 0}); err != nil {
		log.Printf("[test-gamepad] plugin/report failed: %v", err)
		return
	}
	time.Sleep(200 * time.Millisecond)
	gp.Disconnect(0)
	log.Printf("[test-gamepad] ok: plug -> neutral report -> unplug succeeded")
}

func summarizeMs(samples []float64) (avg, p50, p95, p99 float64) {
	if len(samples) == 0 {
		return 0, 0, 0, 0
	}
	cp := make([]float64, len(samples))
	copy(cp, samples)
	sort.Float64s(cp)
	var sum float64
	for _, v := range cp {
		sum += v
	}
	pct := func(p float64) float64 {
		idx := int(p * float64(len(cp)-1))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cp) {
			idx = len(cp) - 1
		}
		return cp[idx]
	}
	return sum / float64(len(cp)), pct(0.50), pct(0.95), pct(0.99)
}

func runCaptureSmokeTest(capturer *host.Capturer, encoderLabel string, isHEVC bool, targetFrames int) {
	if targetFrames < 1 {
		targetFrames = 3
	}
	buf := make([]byte, 2*1024*1024)
	got := 0
	var totalBytes int64
	latMs := make([]float64, 0, targetFrames)
	capMs := make([]float64, 0, targetFrames)
	encMs := make([]float64, 0, targetFrames)
	maxWait := time.Duration(targetFrames)*200*time.Millisecond + 8*time.Second
	if maxWait > 60*time.Second {
		maxWait = 60 * time.Second
	}
	benchStart := time.Now()
	deadline := benchStart.Add(maxWait)
	capturer.RequestIDR()

	codecLabel := proto.CodecH264
	if isHEVC {
		codecLabel = proto.CodecH265
	}
	for got < targetFrames && time.Now().Before(deadline) {
		t0 := time.Now()
		n, key, err := capturer.NextFrame(buf, 500)
		dt := time.Since(t0)
		if err != nil {
			log.Fatalf("[test-capture] NextFrame error: %v", err)
		}
		if n == 0 {
			continue
		}
		got++
		totalBytes += int64(n)
		ms := float64(dt.Microseconds()) / 1000.0
		latMs = append(latMs, ms)
		if cUs, eUs, ok := capturer.LastTimings(); ok {
			capMs = append(capMs, float64(cUs)/1000.0)
			encMs = append(encMs, float64(eUs)/1000.0)
		}
		if targetFrames <= 10 {
			hasSC := hasAnnexBStartCode(buf[:n])
			nalTypes := listNALTypes(buf[:n], isHEVC)
			fmt.Printf("frame %d (%s): %d bytes, %.2f ms, keyframe=%v, annexb=%v, nals=%v\n", got, codecLabel, n, ms, key, hasSC, nalTypes)
		}
	}
	if got == 0 {
		log.Fatalf("[test-capture] failed: 0 frames produced")
	}
	if targetFrames > 3 && len(latMs) > 0 {
		elapsed := time.Since(benchStart).Seconds()
		avg, p50, p95, p99 := summarizeMs(latMs)
		avgKB := float64(totalBytes) / float64(got) / 1024.0
		fps := float64(got) / elapsed
		fmt.Printf("summary (%s | %s): frames=%d total_avg=%.2fms p50=%.2fms p95=%.2fms p99=%.2fms avg_size=%.1fKB fps=%.1f\n",
			codecLabel, encoderLabel, got, avg, p50, p95, p99, avgKB, fps)
		if len(capMs) > 0 && len(encMs) > 0 {
			cAvg, c50, c95, c99 := summarizeMs(capMs)
			eAvg, e50, e95, e99 := summarizeMs(encMs)
			fmt.Printf("breakdown: capture_ms avg=%.2f p50=%.2f p95=%.2f p99=%.2f | encode_ms avg=%.2f p50=%.2f p95=%.2f p99=%.2f\n",
				cAvg, c50, c95, c99, eAvg, e50, e95, e99)
		}
	}
}

func hasAnnexBStartCode(b []byte) bool {
	return (len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 1) ||
		(len(b) >= 3 && b[0] == 0 && b[1] == 0 && b[2] == 1)
}

func listNALTypes(b []byte, isHEVC bool) []byte {
	var out []byte
	for i := 0; i+4 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if isHEVC {
				out = append(out, (b[i+3]>>1)&0x3F)
			} else {
				out = append(out, b[i+3]&0x1F)
			}
			i += 3
		}
	}
	return out
}

func runSignalingLoop(
	serverURL, password, deviceName string,
	info host.Info,
	hevcSupported bool,
	insecure bool,
	capturer *host.Capturer,
	injector *InputInjectorAlias,
	initCfg host.CaptureConfig,
	fileOpts host.FileManagerOptions,
	stopCh <-chan struct{},
	onAuthOK func(),
) error {
	dialCtx, dialCancel := context.WithCancel(context.Background())
	dialWatchDone := make(chan struct{})
	go func() {
		defer close(dialWatchDone)
		select {
		case <-stopCh:
			dialCancel()
		case <-dialCtx.Done():
		}
	}()
	stopDialWatch := func() {
		dialCancel()
		<-dialWatchDone
	}

	usedProxy := false
	dialer := websocket.Dialer{
		Proxy: func(req *http.Request) (*url.URL, error) {
			u, perr := host.WindowsSystemProxyURL(req)
			if perr == nil && u != nil {
				usedProxy = true
			}
			return u, perr
		},
		HandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
	if insecure {
		log.Printf("[host] WARNING: -insecure 已开启，跳过 TLS 证书校验（仅建议用于局域网自签证书测试）")
		dialer.TLSClientConfig.InsecureSkipVerify = true
	}
	conn, _, err := dialer.DialContext(dialCtx, serverURL, http.Header{})
	if err != nil && usedProxy && dialCtx.Err() == nil {
		// Fallback to direct connection only when a system/env proxy was actually used.
		directDialer := dialer
		directDialer.Proxy = nil
		if dconn, _, derr := directDialer.DialContext(dialCtx, serverURL, http.Header{}); derr == nil {
			conn = dconn
			err = nil
		}
	}
	stopDialWatch()
	if err != nil {
		select {
		case <-stopCh:
			return nil
		default:
		}
		return fmt.Errorf("dial %s: %w", serverURL, err)
	}
	defer conn.Close()
	conn.SetReadLimit(256 * 1024)
	_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))

	var writeMu sync.Mutex
	sendSig := func(msg proto.SignalMsg) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(msg)
	}

	if err := sendSig(proto.SignalMsg{
		Type:  proto.MsgAuth,
		Token: password,
		Role:  proto.RoleHost,
	}); err != nil {
		return err
	}

	var authResp proto.SignalMsg
	if err := conn.ReadJSON(&authResp); err != nil {
		return fmt.Errorf("read auth resp: %w", err)
	}
	if authResp.Type != proto.MsgAuthOK {
		return fmt.Errorf("auth rejected: %s", authResp.Message)
	}
	if onAuthOK != nil {
		onAuthOK()
	}
	log.Printf("[host] authenticated as %s", authResp.DeviceID)

	curInfo := capturer.Info()
	if curInfo.Width > 0 && curInfo.Height > 0 {
		info = curInfo
	}
	macAddr := host.DetectPrimaryMAC()
	log.Printf("[host] primary MAC: %q", macAddr)
	if err := sendSig(proto.SignalMsg{
		Type:          proto.MsgHostRegister,
		DeviceName:    deviceName,
		MACAddress:    macAddr,
		Width:         info.Width,
		Height:        info.Height,
		Encoder:       info.Encoder,
		HEVCSupported: hevcSupported,
	}); err != nil {
		return err
	}

	type activeSession interface {
		SessionID() string
		SetAnswer(sdp string) error
		AddICE(raw json.RawMessage) error
		Close()
	}

	var sessMu sync.Mutex
	var active activeSession
	pendingCloseSID := make(map[string]struct{})
	closeActive := func(sid string) bool {
		sessMu.Lock()
		if active != nil && (sid == "" || active.SessionID() == sid) {
			a := active
			active = nil
			sessMu.Unlock()
			a.Close()
			return true
		}
		if sid != "" {
			pendingCloseSID[sid] = struct{}{}
		}
		sessMu.Unlock()
		return false
	}
	defer closeActive("")

	// Heartbeat ping
	loopDone := make(chan struct{})
	pingDone := make(chan struct{})
	defer func() {
		close(loopDone)
		<-pingDone
	}()
	go func() {
		defer close(pingDone)
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				_ = conn.Close()
				return
			case <-loopDone:
				return
			case <-t.C:
				if err := sendSig(proto.SignalMsg{Type: proto.MsgPing}); err != nil {
					return
				}
			}
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			select {
			case <-stopCh:
				return nil
			default:
				return err
			}
		}
		_ = conn.SetReadDeadline(time.Now().Add(75 * time.Second))
		var msg proto.SignalMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}

		switch msg.Type {
		case proto.MsgSessionStart:
			closeActive("")
			iceServers := msg.ICEServers
			if len(iceServers) == 0 {
				iceServers = authResp.ICEServers
			}
			var ps activeSession
			var err error
			onSessClose := func(sid string) {
				if closeActive(sid) {
					_ = sendSig(proto.SignalMsg{
						Type:      proto.MsgSessionStop,
						SessionID: sid,
						Message:   "WebRTC 连接已断开",
					})
				}
			}
			if msg.Purpose == proto.SessionPurposeFile {
				ps, err = host.NewFileOnlyPeerSession(
					msg.SessionID,
					iceServers,
					fileOpts,
					sendSig,
					onSessClose,
				)
			} else {
				sessCfg := initCfg
				if msg.Codec == proto.CodecH265 && hevcSupported {
					sessCfg.Codec = host.CodecH265
				} else if msg.Codec == proto.CodecH264 {
					sessCfg.Codec = host.CodecH264
				}
				ps, err = host.NewPeerSession(
					msg.SessionID,
					iceServers,
					capturer,
					injector,
					sessCfg,
					hevcSupported,
					fileOpts,
					sendSig,
					onSessClose,
				)
			}
			if err != nil {
				log.Printf("[host] start session failed: %v", err)
				_ = sendSig(proto.SignalMsg{Type: proto.MsgSessionStop, SessionID: msg.SessionID, Message: err.Error()})
				continue
			}
			sessMu.Lock()
			if _, pending := pendingCloseSID[msg.SessionID]; pending {
				delete(pendingCloseSID, msg.SessionID)
				sessMu.Unlock()
				ps.Close()
				_ = sendSig(proto.SignalMsg{
					Type:      proto.MsgSessionStop,
					SessionID: msg.SessionID,
					Message:   "WebRTC 连接已断开",
				})
				continue
			}
			active = ps
			sessMu.Unlock()
			log.Printf("[host] session %s started (purpose=%q)", msg.SessionID, msg.Purpose)

		case proto.MsgAnswer:
			sessMu.Lock()
			a := active
			sessMu.Unlock()
			if a != nil && (msg.SessionID == "" || a.SessionID() == msg.SessionID) {
				if err := a.SetAnswer(msg.SDP); err != nil {
					log.Printf("[host] SetAnswer failed: %v", err)
				}
			}

		case proto.MsgICE:
			sessMu.Lock()
			a := active
			sessMu.Unlock()
			if a != nil && len(msg.Candidate) > 0 && (msg.SessionID == "" || a.SessionID() == msg.SessionID) {
				if err := a.AddICE(msg.Candidate); err != nil {
					log.Printf("[host] AddICE failed: %v", err)
				}
			}

		case proto.MsgSessionStop:
			closeActive(msg.SessionID)
		}
	}
}

type InputInjectorAlias = host.InputInjector
