//go:build windows

package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"plumedesk/proto"
)

const (
	disconnectGracePeriod = 8 * time.Second
	udpSocketBufferBytes  = 4 * 1024 * 1024 // 4 MB for high-bitrate keyframe bursts
)

// tunedUDPNet wraps stdnet.Net to enlarge kernel UDP send/receive socket buffers.
type tunedUDPNet struct {
	*stdnet.Net
	bufBytes int
}

func newTunedUDPNet(bufBytes int) (*tunedUDPNet, error) {
	base, err := stdnet.NewNet()
	if err != nil {
		return nil, err
	}
	return &tunedUDPNet{Net: base, bufBytes: bufBytes}, nil
}

func tunePacketConn(pc any, bufBytes int) {
	if bufBytes <= 0 || pc == nil {
		return
	}
	if s, ok := pc.(interface {
		SetReadBuffer(int) error
		SetWriteBuffer(int) error
	}); ok {
		_ = s.SetReadBuffer(bufBytes)
		_ = s.SetWriteBuffer(bufBytes)
	}
}

func (n *tunedUDPNet) ListenPacket(network, address string) (net.PacketConn, error) {
	pc, err := n.Net.ListenPacket(network, address)
	if err == nil {
		tunePacketConn(pc, n.bufBytes)
	}
	return pc, err
}

func (n *tunedUDPNet) ListenUDP(network string, locAddr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := n.Net.ListenUDP(network, locAddr)
	if err == nil {
		tunePacketConn(conn, n.bufBytes)
	}
	return conn, err
}

func (n *tunedUDPNet) DialUDP(network string, laddr, raddr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := n.Net.DialUDP(network, laddr, raddr)
	if err == nil {
		tunePacketConn(conn, n.bufBytes)
	}
	return conn, err
}

type tunedListenConfig struct {
	transport.ListenConfig
	bufBytes int
}

func (lc tunedListenConfig) ListenPacket(ctx context.Context, network, address string) (net.PacketConn, error) {
	pc, err := lc.ListenConfig.ListenPacket(ctx, network, address)
	if err == nil {
		tunePacketConn(pc, lc.bufBytes)
	}
	return pc, err
}

func (n *tunedUDPNet) CreateListenConfig(d *net.ListenConfig) transport.ListenConfig {
	return tunedListenConfig{
		ListenConfig: n.Net.CreateListenConfig(d),
		bufBytes:     n.bufBytes,
	}
}

// videoFrameQueue is a triple-buffered, 1-slot drop-oldest mailbox decoupling capture from WebRTC send.
type videoFrameQueue struct {
	mu         sync.Mutex
	slots      [3][]byte
	prodIdx    int
	pendIdx    int
	consIdx    int
	pendLen    int
	pendDur    time.Duration
	pendKey    bool
	hasPending bool
	notifyCh   chan struct{}
}

func newVideoFrameQueue(initialSize int) *videoFrameQueue {
	return &videoFrameQueue{
		slots: [3][]byte{
			make([]byte, initialSize),
			make([]byte, initialSize),
			make([]byte, initialSize),
		},
		prodIdx:  0,
		pendIdx:  1,
		consIdx:  2,
		notifyCh: make(chan struct{}, 1),
	}
}

func (q *videoFrameQueue) ProducerBuf() []byte {
	q.mu.Lock()
	buf := q.slots[q.prodIdx]
	q.mu.Unlock()
	return buf
}

func (q *videoFrameQueue) GrowProducerBuf(maxSize int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	cur := len(q.slots[q.prodIdx])
	if cur >= maxSize {
		return false
	}
	newSize := cur * 2
	if newSize > maxSize {
		newSize = maxSize
	}
	q.slots[q.prodIdx] = make([]byte, newSize)
	return true
}

func (q *videoFrameQueue) Publish(n int, dur time.Duration, keyframe bool) (dropped bool) {
	q.mu.Lock()
	dropped = q.hasPending
	q.prodIdx, q.pendIdx = q.pendIdx, q.prodIdx
	q.pendLen = n
	q.pendDur = dur
	q.pendKey = keyframe
	q.hasPending = true
	q.mu.Unlock()

	select {
	case q.notifyCh <- struct{}{}:
	default:
	}
	return dropped
}

func (q *videoFrameQueue) Acquire() (data []byte, dur time.Duration, ok bool) {
	q.mu.Lock()
	if !q.hasPending {
		q.mu.Unlock()
		return nil, 0, false
	}
	q.consIdx, q.pendIdx = q.pendIdx, q.consIdx
	n := q.pendLen
	dur = q.pendDur
	q.hasPending = false
	data = q.slots[q.consIdx][:n]
	q.mu.Unlock()
	return data, dur, true
}

func (q *videoFrameQueue) Notify() <-chan struct{} {
	return q.notifyCh
}

// PeerSession owns one active WebRTC connection from a viewer.
type PeerSession struct {
	sessionID string
	capturer    *Capturer
	audioCap    *AudioCapturer
	injector    *InputInjector
	gamepad        *GamepadInjector
	privacy        *PrivacyScreen
	privUploadMu   sync.Mutex
	privUploadChunks []string
	privUploadFit  string
	displayCtrl    *DisplayController
	unlockMgr      *UnlockManager
	cursorMon      *CursorMonitor
	clipMu         sync.Mutex
	clipWatch      *ClipboardWatcher
	fileMgr        *FileManager
	abr            *ABRController
	hiResTimer     *HighResTimer
	virtualDisplay bool
	sendSig        func(proto.SignalMsg) error

	pc       *webrtc.PeerConnection
	videoTrk *webrtc.TrackLocalStaticSample
	audioTrk *webrtc.TrackLocalStaticSample
	inputDC  *webrtc.DataChannel
	ctrlDC   *webrtc.DataChannel
	fileDC   *webrtc.DataChannel

	disconnectMu    sync.Mutex
	disconnectTimer *time.Timer

	lastMonMu    sync.Mutex
	lastMonValid bool
	lastMonLeft  int
	lastMonTop   int
	lastMonW     int
	lastMonH     int
	lastMonCount int

	lastInfoSeq       atomic.Uint64
	pongMu            sync.Mutex
	fullPongSent      bool
	lastPongInfoSeq   uint64
	lastPongPadActive bool

	stopOnce       sync.Once
	stopCh          chan struct{}
	mode            atomic.Int32 // 1 = office, 0 = game
	fps             atomic.Int32
	codec           atomic.Int32 // 0 = H.264, 1 = H.265
	monitorIndex    atomic.Int32
	scaleHeight     atomic.Int32
	hevcSupported   atomic.Bool
	audioAvailable  atomic.Bool
	audioEnabled    atomic.Bool
	gamepadErrLog   atomic.Bool
	encFPS                 atomic.Int64 // stored as fps * 10
	mouseInputSeq          atomic.Uint64
	autoUnlockTriedForLock atomic.Bool
	lastLocked             atomic.Bool
	closed                 atomic.Bool
}

// SessionID returns the signaling session identifier for this PeerSession.
func (ps *PeerSession) SessionID() string {
	return ps.sessionID
}

// NewPeerSession builds a WebRTC PeerConnection, starts capture streaming, and sends the SDP offer.
func NewPeerSession(
	sessionID string,
	iceServers []proto.ICEServer,
	capturer *Capturer,
	injector *InputInjector,
	initialCfg CaptureConfig,
	hevcSupported bool,
	fileOpts FileManagerOptions,
	sendSig func(proto.SignalMsg) error,
	onClose func(sessionID string),
) (*PeerSession, error) {
	// Configure capturer/encoder BEFORE creating WebRTC MediaEngine so we negotiate the actual active codec.
	if err := capturer.UpdateConfig(initialCfg); err != nil {
		log.Printf("[rtc:%s] initial UpdateConfig failed: %v", sessionID, err)
	}
	activeInfo := capturer.Info()
	activeCodec := activeInfo.Codec
	videoMime := webrtc.MimeTypeH264

	m := &webrtc.MediaEngine{}
	if activeCodec == CodecH265 {
		videoMime = webrtc.MimeTypeH265
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeH265,
				ClockRate: 90000,
				RTCPFeedback: []webrtc.RTCPFeedback{
					{Type: "nack"},
					{Type: "nack", Parameter: "pli"},
					{Type: "ccm", Parameter: "fir"},
				},
			},
			PayloadType: 116,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return nil, err
		}
		log.Printf("[rtc:%s] video codec negotiated: H.265 (HEVC)", sessionID)
	} else {
		h264Profiles := []struct {
			pt   webrtc.PayloadType
			fmtp string
		}{
			{96, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=64002a"},  // High 4.2
			{97, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=64001f"},  // High 3.1
			{98, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d002a"},  // Main 4.2
			{99, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d001f"},  // Main 3.1
			{102, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, // Constrained Baseline 3.1
			{103, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f"}, // Baseline 3.1
		}
		for _, p := range h264Profiles {
			if err := m.RegisterCodec(webrtc.RTPCodecParameters{
				RTPCodecCapability: webrtc.RTPCodecCapability{
					MimeType:    webrtc.MimeTypeH264,
					ClockRate:   90000,
					SDPFmtpLine: p.fmtp,
					RTCPFeedback: []webrtc.RTCPFeedback{
						{Type: "nack"},
						{Type: "nack", Parameter: "pli"},
						{Type: "ccm", Parameter: "fir"},
					},
				},
				PayloadType: p.pt,
			}, webrtc.RTPCodecTypeVideo); err != nil {
				return nil, err
			}
		}
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   48000,
			Channels:    2,
			SDPFmtpLine: "minptime=10;useinbandfec=1",
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}

	_ = m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo)

	ir := &interceptor.Registry{}
	ir.Add(&PlayoutDelayInterceptorFactory{})
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		return nil, err
	}

	se := webrtc.SettingEngine{}
	if tn, terr := newTunedUDPNet(udpSocketBufferBytes); terr == nil {
		se.SetNet(tn)
	} else {
		log.Printf("[rtc:%s] tuned UDP net unavailable, using default buffers: %v", sessionID, terr)
	}

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(m),
		webrtc.WithInterceptorRegistry(ir),
		webrtc.WithSettingEngine(se),
	)

	var webrtcICE []webrtc.ICEServer
	for _, s := range iceServers {
		webrtcICE = append(webrtcICE, webrtc.ICEServer{
			URLs:       s.URLs,
			Username:   s.Username,
			Credential: s.Credential,
		})
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers:   webrtcICE,
		BundlePolicy: webrtc.BundlePolicyMaxBundle,
	})
	if err != nil {
		return nil, fmt.Errorf("new peer connection: %w", err)
	}

	videoTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: videoMime},
		"video",
		"plumedesk",
	)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}

	sender, err := pc.AddTrack(videoTrack)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}

	initBitrate := int(initialCfg.BitrateKbps)
	if initBitrate < 600 {
		initBitrate = 4000
	}

	ps := &PeerSession{
		sessionID:      sessionID,
		capturer:       capturer,
		injector:       injector,
		gamepad:        NewGamepadInjector(),
		privacy:        NewPrivacyScreen(),
		displayCtrl:    NewDisplayController(),
		unlockMgr:      NewUnlockManager(),
		cursorMon:      NewCursorMonitor(),
		abr:            NewABRController(initBitrate),
		hiResTimer:     NewHighResTimer(),
		virtualDisplay: DetectVirtualDisplay(),
		sendSig:        sendSig,
		pc:             pc,
		videoTrk:       videoTrack,
		stopCh:         make(chan struct{}),
	}
	initOK := false
	defer func() {
		if !initOK {
			ps.Close()
		}
	}()
	ps.mode.Store(initialCfg.OfficeMode)
	ps.fps.Store(initialCfg.FPS)
	ps.codec.Store(activeCodec)
	ps.monitorIndex.Store(initialCfg.MonitorIndex)
	ps.scaleHeight.Store(initialCfg.Height)
	ps.hevcSupported.Store(hevcSupported)
	log.Printf("[gamepad:%s] ViGEmBus available=%v", sessionID, ps.gamepad.Available())

	// Optional WASAPI loopback + Opus audio track (graceful fallback if unavailable).
	if audioCap, aerr := NewAudioCapturer(capturer.DLLPath(), 96000); aerr == nil {
		audioTrack, terr := webrtc.NewTrackLocalStaticSample(
			webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeOpus,
				ClockRate: 48000,
				Channels:  2,
			},
			"audio",
			"plumedesk",
		)
		if terr == nil {
			if audioSender, serr := pc.AddTrack(audioTrack); serr == nil {
				ps.audioCap = audioCap
				ps.audioTrk = audioTrack
				ps.audioAvailable.Store(true)
				ps.audioEnabled.Store(true)
				go func() {
					rtcpBuf := make([]byte, 1500)
					for {
						if _, _, rerr := audioSender.Read(rtcpBuf); rerr != nil {
							return
						}
					}
				}()
				ai := audioCap.Info()
				log.Printf("[audio:%s] ready: %s (%dHz %dch %dbps)", sessionID, ai.DeviceName, ai.SampleRate, ai.Channels, ai.BitrateBps)
			} else {
				log.Printf("[audio:%s] AddTrack failed: %v", sessionID, serr)
				audioCap.Close()
			}
		} else {
			log.Printf("[audio:%s] NewTrackLocalStaticSample failed: %v", sessionID, terr)
			audioCap.Close()
		}
	} else {
		log.Printf("[audio:%s] unavailable, continuing video-only: %v", sessionID, aerr)
	}

	// Ordered, no-retransmit channel for high-frequency mouse moves / wheel (prevents stale coords overwriting newer ones).
	orderedTrue := true
	maxRetrans := uint16(0)
	inputDC, err := pc.CreateDataChannel("input", &webrtc.DataChannelInit{
		Ordered:        &orderedTrue,
		MaxRetransmits: &maxRetrans,
	})
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	ps.inputDC = inputDC
	inputDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		ps.handleInputBinary(msg.Data)
	})

	// Reliable, ordered channel for clicks, keys, mode switch, display, ABR, cursor, clipboard.
	ctrlDC, err := pc.CreateDataChannel("ctrl", &webrtc.DataChannelInit{
		Ordered: &orderedTrue,
	})
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	ps.ctrlDC = ctrlDC
	ctrlDC.OnOpen(func() {
		if ps.closed.Load() {
			return
		}
		ps.sendStatusPong(0)
		ps.maybeTriggerAutoUnlock()
		go ps.cursorLoop()
		cw := NewClipboardWatcher(func(text string) {
			if ps.closed.Load() {
				return
			}
			ps.sendCtrl(proto.CtrlMsg{
				Type: proto.CtrlClipboardDat,
				Text: text,
				Auto: true,
			})
		})
		ps.clipMu.Lock()
		if ps.closed.Load() {
			ps.clipMu.Unlock()
			cw.Close()
			return
		}
		prev := ps.clipWatch
		ps.clipWatch = cw
		ps.clipMu.Unlock()
		if prev != nil {
			prev.Close()
		}
	})
	ctrlDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		ps.handleCtrlJSON(msg.Data)
	})

	// Reliable, ordered channel for bidirectional chunked file transfers.
	fileDC, err := pc.CreateDataChannel("file", &webrtc.DataChannelInit{
		Ordered: &orderedTrue,
	})
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	ps.fileDC = fileDC
	tr := &dcFileTransport{dc: fileDC, lowCh: make(chan struct{})}
	fileDC.SetBufferedAmountLowThreshold(256 * 1024)
	fileDC.OnBufferedAmountLow(func() {
		tr.signalLow()
	})
	ps.fileMgr = NewFileManagerWithOptions(tr, fileOpts)
	fileDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		if msg.IsString {
			ps.fileMgr.HandleText(msg.Data)
		} else {
			ps.fileMgr.HandleBinary(msg.Data)
		}
	})

	// Listen for RTCP PLI/FIR to request immediate IDR keyframes.
	go func() {
		rtcpBuf := make([]byte, 1500)
		for {
			n, _, rerr := sender.Read(rtcpBuf)
			if rerr != nil {
				return
			}
			pkts, perr := rtcp.Unmarshal(rtcpBuf[:n])
			if perr != nil {
				continue
			}
			for _, p := range pkts {
				switch p.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					ps.capturer.RequestIDR()
				}
			}
		}
	}()

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		raw, err := json.Marshal(c.ToJSON())
		if err != nil {
			return
		}
		_ = ps.sendSig(proto.SignalMsg{
			Type:      proto.MsgICE,
			SessionID: sessionID,
			Candidate: raw,
		})
	})

	var notifyCloseOnce sync.Once
	notifyClose := func() {
		if onClose == nil {
			return
		}
		notifyCloseOnce.Do(func() {
			onClose(sessionID)
		})
	}

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		log.Printf("[rtc:%s] state=%s", sessionID, state.String())
		switch state {
		case webrtc.PeerConnectionStateConnected:
			ps.cancelDisconnectTimer()
			ps.capturer.RequestIDR()
		case webrtc.PeerConnectionStateDisconnected:
			log.Printf("[rtc:%s] disconnected, waiting %s for recovery", sessionID, disconnectGracePeriod)
			ps.startDisconnectTimer(disconnectGracePeriod, func() {
				log.Printf("[rtc:%s] disconnect grace period (%s) expired, closing session", sessionID, disconnectGracePeriod)
				ps.Close()
				notifyClose()
			})
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			ps.cancelDisconnectTimer()
			ps.Close()
			notifyClose()
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		_ = pc.Close()
		return nil, err
	}
	if err := sendSig(proto.SignalMsg{
		Type:      proto.MsgOffer,
		SessionID: sessionID,
		SDP:       offer.SDP,
	}); err != nil {
		_ = pc.Close()
		return nil, err
	}

	ps.syncMonitorRect()
	ps.capturer.RequestIDR()
	if ps.mode.Load() == 0 {
		ps.hiResTimer.Enable()
	}
	initOK = true
	vfq := newVideoFrameQueue(2 * 1024 * 1024)
	go ps.videoSendLoop(vfq)
	go ps.captureLoop(vfq)
	if ps.audioCap != nil && ps.audioTrk != nil {
		go ps.audioLoop()
	}
	return ps, nil
}

func (ps *PeerSession) syncMonitorRect() bool {
	// Read InfoSeq before Info so a concurrent refresh cannot be skipped.
	seq, hasSeq := ps.capturer.InfoSeq()
	if hasSeq && seq != 0 && ps.lastInfoSeq.Load() == seq {
		return false
	}

	info := ps.capturer.Info()
	srcW := info.SrcWidth
	srcH := info.SrcHeight
	if srcW <= 0 || srcH <= 0 {
		srcW, srcH = info.Width, info.Height
	}
	ps.injector.SetMonitorRect(info.MonitorLeft, info.MonitorTop, srcW, srcH, info.MonitorCount)

	ps.lastMonMu.Lock()
	changed := !ps.lastMonValid ||
		ps.lastMonLeft != info.MonitorLeft ||
		ps.lastMonTop != info.MonitorTop ||
		ps.lastMonW != srcW ||
		ps.lastMonH != srcH ||
		ps.lastMonCount != info.MonitorCount
	ps.lastMonValid = true
	ps.lastMonLeft = info.MonitorLeft
	ps.lastMonTop = info.MonitorTop
	ps.lastMonW = srcW
	ps.lastMonH = srcH
	ps.lastMonCount = info.MonitorCount
	ps.lastMonMu.Unlock()
	if hasSeq && seq != 0 {
		ps.lastInfoSeq.Store(seq)
	}
	if changed {
		vx, vy, vw, vh, sysMons := VirtualScreenInfo()
		log.Printf("[display:%s] monitor rect updated: mon=%d rect=(%d,%d %dx%d) dllMons=%d virtual=(%d,%d %dx%d) sysMons=%d",
			ps.sessionID, info.MonitorIndex, info.MonitorLeft, info.MonitorTop, srcW, srcH, info.MonitorCount, vx, vy, vw, vh, sysMons)
	}
	return changed
}

func (ps *PeerSession) currentConfig() CaptureConfig {
	return CaptureConfig{
		Width:        0,
		Height:       ps.scaleHeight.Load(),
		FPS:          ps.fps.Load(),
		BitrateKbps:  int32(ps.abr.CurrentKbps()),
		OfficeMode:   ps.mode.Load(),
		MonitorIndex: ps.monitorIndex.Load(),
		Codec:        ps.codec.Load(),
	}
}

func (ps *PeerSession) sendStatusPong(ts int64) {
	locked := IsSessionLocked()
	prevLocked := ps.lastLocked.Swap(locked)
	if prevLocked != locked && ps.injector != nil {
		go func() {
			_ = ps.injector.SyncDesktopNow()
		}()
	}
	if !locked {
		ps.autoUnlockTriedForLock.Store(false)
	}
	padActive := ps.gamepad != nil && ps.gamepad.Active()

	seq, hasSeq := ps.capturer.InfoSeq()
	needFull := ts == 0 || !hasSeq || seq == 0
	if !needFull {
		ps.pongMu.Lock()
		needFull = !ps.fullPongSent || seq != ps.lastPongInfoSeq || padActive != ps.lastPongPadActive
		ps.pongMu.Unlock()
	}

	if !needFull {
		ps.sendCtrl(proto.CtrlMsg{
			Type:         proto.CtrlPong,
			Timestamp:    ts,
			CurrentFPS:   float64(ps.encFPS.Load()) / 10.0,
			ActualKbps:   ps.abr.CurrentKbps(),
			ScreenLocked: &locked,
		})
		if locked {
			ps.maybeTriggerAutoUnlock()
		}
		return
	}

	info := ps.capturer.Info()
	monIdx := info.MonitorIndex
	scaleH := int(ps.scaleHeight.Load())
	hevcAvail := ps.hevcSupported.Load()
	audioAvail := ps.audioAvailable.Load()
	audioOn := ps.audioEnabled.Load()
	padAvail := ps.gamepad != nil && ps.gamepad.Available()
	privOn := ps.privacy != nil && ps.privacy.Enabled()
	privCfg := LoadPrivacyConfig()
	privHasImg := HasPrivacyImage()
	vddAvail := ps.virtualDisplay
	unlockCfg := ps.unlockMgr != nil && ps.unlockMgr.Configured()
	autoUnlockOn := ps.unlockMgr != nil && ps.unlockMgr.AutoUnlockEnabled()
	secDeskOK := CanAccessSecureDesktop()
	resp := proto.CtrlMsg{
		Type:             proto.CtrlPong,
		Timestamp:        ts,
		CurrentFPS:       float64(ps.encFPS.Load()) / 10.0,
		Encoder:          info.Encoder,
		Codec:            info.CodecName(),
		HEVCSupported:    &hevcAvail,
		Width:            info.Width,
		Height:           info.Height,
		MonitorIndex:     &monIdx,
		ScaleHeight:      &scaleH,
		Monitors:         ps.capturer.Monitors(),
		ActualKbps:       ps.abr.CurrentKbps(),
		AudioAvailable:   &audioAvail,
		AudioEnabled:     &audioOn,
		GamepadAvailable: &padAvail,
		GamepadActive:    &padActive,
		PrivacyEnabled:   &privOn,
		PrivacyMode:      privCfg.Mode,
		PrivacyFit:       privCfg.Fit,
		PrivacyHasImage:  &privHasImg,
		VirtualDisplay:   &vddAvail,
		ScreenLocked:     &locked,
		UnlockConfigured: &unlockCfg,
		AutoUnlock:       &autoUnlockOn,
		SecureDesktopOK:  &secDeskOK,
	}
	if hasSeq && seq != 0 {
		ps.pongMu.Lock()
		ps.fullPongSent = true
		ps.lastPongInfoSeq = seq
		ps.lastPongPadActive = padActive
		ps.pongMu.Unlock()
	}
	ps.sendCtrl(resp)
	if locked {
		ps.maybeTriggerAutoUnlock()
	}
}

func (ps *PeerSession) maybeTriggerAutoUnlock() {
	if ps.closed.Load() || ps.unlockMgr == nil {
		return
	}
	if !IsSessionLocked() {
		ps.autoUnlockTriedForLock.Store(false)
		return
	}
	if !ps.unlockMgr.AutoUnlockEnabled() || !ps.unlockMgr.Configured() {
		return
	}
	if !ps.autoUnlockTriedForLock.CompareAndSwap(false, true) {
		return
	}
	go func() {
		ok, msg := ps.unlockMgr.UnlockNow(ps.injector, "")
		okFlag := ok
		ps.sendCtrl(proto.CtrlMsg{
			Type:    proto.CtrlUnlockResult,
			OK:      &okFlag,
			Message: msg,
		})
		ps.sendStatusPong(0)
	}()
}

func (ps *PeerSession) audioLoop() {
	buf := make([]byte, 4096)
	for {
		select {
		case <-ps.stopCh:
			return
		default:
		}
		if ps.audioCap == nil || ps.audioTrk == nil {
			return
		}
		n, durMs, err := ps.audioCap.NextPacket(buf, 20)
		if err != nil {
			if ps.closed.Load() {
				return
			}
			log.Printf("[audio:%s] capture error: %v", ps.sessionID, err)
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if n == 0 || !ps.audioEnabled.Load() {
			continue
		}
		if durMs <= 0 {
			durMs = 20
		}
		if werr := ps.audioTrk.WriteSample(media.Sample{
			Data:     buf[:n],
			Duration: time.Duration(durMs) * time.Millisecond,
		}); werr != nil {
			if ps.closed.Load() {
				return
			}
		}
	}
}

func (ps *PeerSession) cursorLoop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var desk ThreadDesktopSwitcher
	_ = desk.Sync(false)
	lastDeskSync := time.Now()

	ticker := time.NewTicker(33 * time.Millisecond)
	defer ticker.Stop()

	lastShape := ""
	var lastX, lastY uint16
	hasLastPos := false
	lastReportedSeq := uint64(0)
	first := true

	sendCurrent := func() {
		if time.Since(lastDeskSync) >= 200*time.Millisecond {
			_ = desk.Sync(false)
			lastDeskSync = time.Now()
		}
		if ps.syncMonitorRect() {
			ps.sendStatusPong(0)
		}
		st := ps.cursorMon.CurrentState()
		curSeq := ps.mouseInputSeq.Load()
		nx, ny, ok := ps.injector.ScreenToMonitorNorm(st.X, st.Y)
		validPos := st.Valid && ok
		posChanged := validPos && (!hasLastPos || nx != lastX || ny != lastY)
		seqChanged := validPos && curSeq != lastReportedSeq
		shapeChanged := first || st.Shape != lastShape
		if !shapeChanged && !posChanged && !seqChanged {
			return
		}
		first = false
		lastShape = st.Shape
		if !shapeChanged && validPos {
			lastX, lastY = nx, ny
			hasLastPos = true
			lastReportedSeq = curSeq
			pkt := proto.EncodeCursorPos(nx, ny)
			if ps.sendInputBinary(pkt[:]) {
				return
			}
		}
		msg := proto.CtrlMsg{
			Type:   proto.CtrlCursor,
			Cursor: st.Shape,
		}
		if validPos {
			lastX, lastY = nx, ny
			hasLastPos = true
			lastReportedSeq = curSeq
			cx, cy := nx, ny
			msg.X = &cx
			msg.Y = &cy
		}
		ps.sendCtrl(msg)
	}

	sendCurrent()
	for {
		select {
		case <-ps.stopCh:
			return
		case <-ticker.C:
			if ps.closed.Load() {
				return
			}
			sendCurrent()
		}
	}
}

func (ps *PeerSession) SetAnswer(sdp string) error {
	return ps.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  sdp,
	})
}

func (ps *PeerSession) AddICE(raw json.RawMessage) error {
	var init webrtc.ICECandidateInit
	if err := json.Unmarshal(raw, &init); err != nil {
		return err
	}
	return ps.pc.AddICECandidate(init)
}

func (ps *PeerSession) videoSendLoop(vfq *videoFrameQueue) {
	for {
		select {
		case <-ps.stopCh:
			return
		case <-vfq.Notify():
		}
		for {
			data, dur, ok := vfq.Acquire()
			if !ok {
				break
			}
			if werr := ps.videoTrk.WriteSample(media.Sample{
				Data:     data,
				Duration: dur,
			}); werr != nil {
				if ps.closed.Load() {
					return
				}
			}
		}
	}
}

func (ps *PeerSession) captureLoop(vfq *videoFrameQueue) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const maxBufSize = 8 * 1024 * 1024
	lastFrameAt := time.Now()
	frames := 0
	windowStart := time.Now()

	paceTimer := time.NewTimer(time.Hour)
	if !paceTimer.Stop() {
		select {
		case <-paceTimer.C:
		default:
		}
	}
	defer paceTimer.Stop()

	for {
		select {
		case <-ps.stopCh:
			return
		default:
		}

		frameStart := time.Now()
		targetFPS := int(ps.fps.Load())
		if targetFPS < 1 {
			targetFPS = 60
		}
		timeoutMs := 100
		if ps.mode.Load() == 0 {
			timeoutMs = 1000 / targetFPS
			if timeoutMs < 4 {
				timeoutMs = 4
			}
		}

		n, keyframe, err := ps.capturer.NextFrame(vfq.ProducerBuf(), timeoutMs)
		if err != nil {
			if err.Error() == "capture buffer too small" || containsStr(err.Error(), "buffer too small") {
				if vfq.GrowProducerBuf(maxBufSize) {
					ps.capturer.RequestIDR()
					continue
				}
			}
			log.Printf("[capture:%s] error: %v", ps.sessionID, err)
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if n == 0 {
			continue
		}

		now := time.Now()
		dur := now.Sub(lastFrameAt)
		lastFrameAt = now
		if dur <= 0 || dur > 200*time.Millisecond {
			dur = time.Second / time.Duration(targetFPS)
		}

		if dropped := vfq.Publish(n, dur, keyframe); dropped {
			ps.capturer.RequestIDR()
		}
		if ps.syncMonitorRect() {
			ps.sendStatusPong(0)
		}

		frames++
		if dt := now.Sub(windowStart); dt >= time.Second {
			ps.encFPS.Store(int64(float64(frames) / dt.Seconds() * 10))
			frames = 0
			windowStart = now
		}

		// Frame pacing in game mode (reuses a single timer; accounts for capture/encode time).
		if ps.mode.Load() == 0 {
			targetDur := time.Second / time.Duration(targetFPS)
			if elapsed := time.Since(frameStart); elapsed < targetDur {
				paceTimer.Reset(targetDur - elapsed)
				select {
				case <-ps.stopCh:
					return
				case <-paceTimer.C:
				}
			}
		}
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexSub(s, sub) >= 0)
}

func indexSub(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func (ps *PeerSession) handleInputBinary(data []byte) {
	if ps.closed.Load() {
		return
	}
	pkt, err := proto.DecodeInputPacket(data)
	if err != nil {
		return
	}
	switch pkt.Type {
	case proto.InputMouseMoveAbs:
		ps.injector.MoveAbs(pkt.AbsX, pkt.AbsY)
		ps.mouseInputSeq.Add(1)
	case proto.InputMouseMoveRel:
		ps.injector.MoveRel(pkt.DX, pkt.DY)
		ps.mouseInputSeq.Add(1)
	case proto.InputMouseWheel:
		ps.injector.Wheel(pkt.DX, pkt.DY)
	case proto.InputGamepad:
		if ps.gamepad != nil {
			if err := ps.gamepad.Update(pkt.Gamepad); err != nil && !ps.gamepadErrLog.Swap(true) {
				log.Printf("[gamepad:%s] update failed: %v", ps.sessionID, err)
			}
		}
	}
}

func (ps *PeerSession) handleCtrlJSON(data []byte) {
	if ps.closed.Load() {
		return
	}
	var msg proto.CtrlMsg
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	switch msg.Type {
	case proto.CtrlMouseBtn:
		ps.injector.MouseButton(msg.Button, msg.Down, msg.X, msg.Y)
		ps.mouseInputSeq.Add(1)
	case proto.CtrlMouseMove:
		if msg.X != nil && msg.Y != nil {
			ps.injector.MoveAbs(*msg.X, *msg.Y)
			ps.mouseInputSeq.Add(1)
		}
	case proto.CtrlKey:
		ps.injector.Key(msg.Code, msg.Down)
		if msg.Down && msg.Code == "Delete" && ps.injector.IsCtrlAltDown() {
			go func() {
				_ = SendSAS()
			}()
		}
	case proto.CtrlTypeText:
		if msg.Text != "" {
			ps.injector.TypeText(msg.Text)
		}
	case proto.CtrlRequestIDR:
		ps.capturer.RequestIDR()

	case proto.CtrlMode:
		office := ps.mode.Load()
		if msg.Mode == proto.ModeGame {
			office = 0
		} else if msg.Mode == proto.ModeOffice {
			office = 1
		}
		fps := ps.fps.Load()
		if msg.FPS > 0 {
			f := msg.FPS
			if f > 240 {
				f = 240
			}
			fps = int32(f)
		}
		if msg.BitrateKbps >= 300 {
			br := msg.BitrateKbps
			if br > 100000 {
				br = 100000
			}
			ps.abr.SetMaxKbps(br)
		}
		if msg.AutoBitrate != nil {
			ps.abr.SetEnabled(*msg.AutoBitrate)
		}
		ps.mode.Store(office)
		ps.fps.Store(fps)
		if office == 0 {
			ps.hiResTimer.Enable()
		} else {
			ps.hiResTimer.Disable()
		}
		cfg := ps.currentConfig()
		if err := ps.capturer.UpdateConfig(cfg); err != nil {
			log.Printf("[rtc:%s] UpdateConfig mode failed: %v", ps.sessionID, err)
		}
		ps.capturer.RequestIDR()
		ps.sendStatusPong(0)
		log.Printf("[rtc:%s] mode=%s fps=%d max_br=%dkbps cur_br=%dkbps",
			ps.sessionID, msg.Mode, fps, ps.abr.MaxKbps(), ps.abr.CurrentKbps())

	case proto.CtrlDisplay:
		if msg.MonitorIndex != nil && *msg.MonitorIndex >= 0 {
			idx := *msg.MonitorIndex
			if idx > 31 {
				idx = 31
			}
			ps.monitorIndex.Store(int32(idx))
		}
		if msg.ScaleHeight != nil && *msg.ScaleHeight >= 0 {
			sh := *msg.ScaleHeight
			if sh > 0 && sh < 144 {
				sh = 144
			} else if sh > 8640 {
				sh = 8640
			}
			ps.scaleHeight.Store(int32(sh))
		}
		cfg := ps.currentConfig()
		if err := ps.capturer.UpdateConfig(cfg); err != nil {
			log.Printf("[rtc:%s] UpdateConfig display failed: %v", ps.sessionID, err)
		}
		info := ps.capturer.Info()
		ps.monitorIndex.Store(int32(info.MonitorIndex))
		ps.syncMonitorRect()
		ps.capturer.RequestIDR()
		ps.sendStatusPong(0)
		log.Printf("[rtc:%s] display monitor=%d scaleH=%d -> %dx%d encoder=%q",
			ps.sessionID, info.MonitorIndex, ps.scaleHeight.Load(), info.Width, info.Height, info.Encoder)

	case proto.CtrlClientStats:
		if _, changed := ps.abr.OnFeedback(msg.LossPct, msg.JitterMs, msg.RTTMs, time.Now()); changed {
			lossPct, jitterMs, rttMs := msg.LossPct, msg.JitterMs, msg.RTTMs
			go func() {
				if ps.closed.Load() {
					return
				}
				targetBr := int32(ps.abr.CurrentKbps())
				if err := ps.capturer.SetBitrate(targetBr); err == nil {
					log.Printf("[abr:%s] adjusted bitrate=%dkbps (loss=%.1f%% jitter=%.1fms rtt=%dms)",
						ps.sessionID, targetBr, lossPct, jitterMs, rttMs)
					return
				}
				cfg := ps.currentConfig()
				cfg.BitrateKbps = targetBr
				if err := ps.capturer.UpdateConfig(cfg); err != nil {
					log.Printf("[abr:%s] UpdateConfig failed: %v", ps.sessionID, err)
				} else {
					log.Printf("[abr:%s] adjusted bitrate=%dkbps (loss=%.1f%% jitter=%.1fms rtt=%dms)",
						ps.sessionID, targetBr, lossPct, jitterMs, rttMs)
				}
			}()
		}

	case proto.CtrlPing:
		ps.sendStatusPong(msg.Timestamp)

	case proto.CtrlAudio:
		if msg.AudioEnabled != nil {
			ps.audioEnabled.Store(*msg.AudioEnabled)
			log.Printf("[audio:%s] enabled=%v", ps.sessionID, *msg.AudioEnabled)
		}
		ps.sendStatusPong(0)

	case proto.CtrlGamepadDisconnect:
		if ps.gamepad != nil {
			idx := uint8(0)
			if msg.GamepadIndex != nil && *msg.GamepadIndex >= 0 && *msg.GamepadIndex < maxGamepadSlots {
				idx = uint8(*msg.GamepadIndex)
			}
			ps.gamepad.Disconnect(idx)
		}
		ps.sendStatusPong(0)

	case proto.CtrlPrivacy:
		if ps.privacy != nil && msg.PrivacyEnabled != nil {
			if err := ps.privacy.SetEnabled(*msg.PrivacyEnabled); err != nil {
				log.Printf("[privacy:%s] failed: %v", ps.sessionID, err)
			} else {
				log.Printf("[privacy:%s] enabled=%v", ps.sessionID, *msg.PrivacyEnabled)
			}
		}
		ps.sendStatusPong(0)

	case proto.CtrlPrivacyImage:
		if msg.PrivacyClear {
			if err := ClearPrivacyImage(); err != nil {
				log.Printf("[privacy:%s] clear image failed: %v", ps.sessionID, err)
			} else if ps.privacy != nil {
				ps.privacy.ReloadImage()
			}
			ps.privUploadMu.Lock()
			ps.privUploadChunks = nil
			ps.privUploadMu.Unlock()
			ps.sendStatusPong(0)
			return
		}
		if msg.PrivacyImageB64 != "" && msg.PrivacyTotal > 0 {
			const maxChunks = 256
			const maxChunkChars = 64 * 1024
			const maxTotalChars = (MaxPrivacyImageBytes*4)/3 + 1024
			if msg.PrivacyTotal > maxChunks || msg.PrivacySeq < 0 || msg.PrivacySeq >= msg.PrivacyTotal || len(msg.PrivacyImageB64) > maxChunkChars {
				ps.privUploadMu.Lock()
				ps.privUploadChunks = nil
				ps.privUploadMu.Unlock()
				ps.sendStatusPong(0)
				return
			}
			ps.privUploadMu.Lock()
			if msg.PrivacySeq == 0 || len(ps.privUploadChunks) != msg.PrivacyTotal {
				ps.privUploadChunks = make([]string, msg.PrivacyTotal)
				ps.privUploadFit = msg.PrivacyFit
			}
			ps.privUploadChunks[msg.PrivacySeq] = msg.PrivacyImageB64
			complete := true
			totalChars := 0
			for _, ch := range ps.privUploadChunks {
				if ch == "" {
					complete = false
					break
				}
				totalChars += len(ch)
			}
			if !complete {
				ps.privUploadMu.Unlock()
				return
			}
			fit := ps.privUploadFit
			if totalChars > maxTotalChars {
				ps.privUploadChunks = nil
				ps.privUploadMu.Unlock()
				log.Printf("[privacy:%s] upload rejected: total base64 length %d exceeds limit", ps.sessionID, totalChars)
				ps.sendStatusPong(0)
				return
			}
			joined := strings.Join(ps.privUploadChunks, "")
			ps.privUploadChunks = nil
			ps.privUploadMu.Unlock()

			if idx := strings.Index(joined, ","); idx >= 0 && strings.HasPrefix(joined[:idx], "data:") {
				joined = joined[idx+1:]
			}
			if raw, err := base64.StdEncoding.DecodeString(joined); err != nil {
				log.Printf("[privacy:%s] decode image failed: %v", ps.sessionID, err)
			} else if err := SavePrivacyImageBytes(raw, fit); err != nil {
				log.Printf("[privacy:%s] save image failed: %v", ps.sessionID, err)
			} else {
				log.Printf("[privacy:%s] custom privacy image saved (%d bytes, fit=%s)", ps.sessionID, len(raw), fit)
				if ps.privacy != nil {
					ps.privacy.ReloadImage()
				}
			}
			ps.sendStatusPong(0)
			return
		}
		if msg.PrivacyMode != "" || msg.PrivacyFit != "" {
			cfg := LoadPrivacyConfig()
			if msg.PrivacyMode != "" {
				cfg.Mode = msg.PrivacyMode
			}
			if msg.PrivacyFit != "" {
				cfg.Fit = msg.PrivacyFit
			}
			if err := SavePrivacyConfig(cfg); err != nil {
				log.Printf("[privacy:%s] save config failed: %v", ps.sessionID, err)
			} else if ps.privacy != nil {
				ps.privacy.ReloadImage()
			}
		}
		ps.sendStatusPong(0)

	case proto.CtrlMatchRes:
		if ps.displayCtrl != nil {
			if msg.Restore {
				if err := ps.displayCtrl.Restore(); err != nil {
					log.Printf("[display:%s] restore resolution failed: %v", ps.sessionID, err)
				} else {
					log.Printf("[display:%s] restored original resolution", ps.sessionID)
				}
			} else if msg.Width > 0 && msg.Height > 0 {
				w, h := msg.Width, msg.Height
				if w < 640 {
					w = 640
				} else if w > 16384 {
					w = 16384
				}
				if h < 480 {
					h = 480
				} else if h > 16384 {
					h = 16384
				}
				info := ps.capturer.Info()
				devName := FindDisplayDeviceByRect(info.MonitorLeft, info.MonitorTop)
				if mode, err := ps.displayCtrl.MatchResolution(devName, w, h); err != nil {
					log.Printf("[display:%s] match resolution failed: %v", ps.sessionID, err)
				} else {
					log.Printf("[display:%s] matched resolution %dx%d@%dHz on %q", ps.sessionID, mode.Width, mode.Height, mode.Refresh, devName)
				}
			}
			_ = ps.capturer.UpdateConfig(ps.currentConfig())
			ps.syncMonitorRect()
			ps.capturer.RequestIDR()
		}
		ps.sendStatusPong(0)

	case proto.CtrlPower:
		action := msg.Action
		log.Printf("[power:%s] executing action=%q", ps.sessionID, action)
		go func() {
			if action == "restart" || action == "shutdown" {
				time.Sleep(150 * time.Millisecond)
			}
			if err := ExecutePowerAction(action); err != nil {
				log.Printf("[power:%s] action %q failed: %v", ps.sessionID, action, err)
			}
		}()

	case proto.CtrlClipboardSet:
		ps.clipMu.Lock()
		cw := ps.clipWatch
		ps.clipMu.Unlock()
		if cw != nil {
			cw.MarkRemoteSet(msg.Text)
		}
		SetClipboardText(msg.Text)

	case proto.CtrlClipboardGet:
		text := GetClipboardText()
		ps.sendCtrl(proto.CtrlMsg{
			Type: proto.CtrlClipboardDat,
			Text: text,
		})

	case proto.CtrlSAS:
		go func() {
			if err := SendSAS(); err != nil {
				log.Printf("[sas:%s] SendSAS failed: %v", ps.sessionID, err)
			} else {
				log.Printf("[sas:%s] SendSAS triggered", ps.sessionID)
			}
		}()

	case proto.CtrlUnlockConfig:
		if ps.unlockMgr == nil {
			break
		}
		if msg.Clear {
			err := ps.unlockMgr.Clear()
			okFlag := err == nil
			resMsg := "已清除本地自动解锁凭证"
			if err != nil {
				resMsg = "清除凭证失败: " + err.Error()
			}
			ps.sendCtrl(proto.CtrlMsg{Type: proto.CtrlUnlockResult, OK: &okFlag, Message: resMsg})
			ps.sendStatusPong(0)
			break
		}
		err := ps.unlockMgr.Save(msg.Text, msg.AutoUnlock)
		okFlag := err == nil
		resMsg := "已更新自动解锁设置"
		if err != nil {
			resMsg = "保存自动解锁设置失败: " + err.Error()
		} else if msg.Text != "" {
			resMsg = "解锁密码已使用 Windows DPAPI 加密保存于本机"
		}
		ps.sendCtrl(proto.CtrlMsg{Type: proto.CtrlUnlockResult, OK: &okFlag, Message: resMsg})
		ps.sendStatusPong(0)

	case proto.CtrlUnlockNow:
		if ps.unlockMgr == nil {
			break
		}
		secret := msg.Text
		save := msg.Save
		autoFlag := msg.AutoUnlock
		go func() {
			if save && secret != "" {
				if err := ps.unlockMgr.Save(secret, autoFlag); err != nil {
					log.Printf("[unlock:%s] save credential failed: %v", ps.sessionID, err)
				}
			}
			ok, resMsg := ps.unlockMgr.UnlockNow(ps.injector, secret)
			okFlag := ok
			ps.sendCtrl(proto.CtrlMsg{
				Type:    proto.CtrlUnlockResult,
				OK:      &okFlag,
				Message: resMsg,
			})
			ps.sendStatusPong(0)
		}()
	}
}

func (ps *PeerSession) sendInputBinary(data []byte) bool {
	dc := ps.inputDC
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return false
	}
	return dc.Send(data) == nil
}

func (ps *PeerSession) sendCtrl(msg proto.CtrlMsg) {
	if ps.ctrlDC == nil {
		return
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_ = ps.ctrlDC.SendText(string(raw))
}

func (ps *PeerSession) startDisconnectTimer(grace time.Duration, onTimeout func()) {
	ps.disconnectMu.Lock()
	defer ps.disconnectMu.Unlock()
	if ps.closed.Load() {
		return
	}
	if ps.disconnectTimer != nil {
		ps.disconnectTimer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(grace, func() {
		ps.disconnectMu.Lock()
		active := ps.disconnectTimer == timer && !ps.closed.Load()
		if active {
			ps.disconnectTimer = nil
		}
		ps.disconnectMu.Unlock()
		if active && onTimeout != nil {
			onTimeout()
		}
	})
	ps.disconnectTimer = timer
}

func (ps *PeerSession) cancelDisconnectTimer() {
	ps.disconnectMu.Lock()
	defer ps.disconnectMu.Unlock()
	if ps.disconnectTimer != nil {
		ps.disconnectTimer.Stop()
		ps.disconnectTimer = nil
	}
}

// Close tears down the WebRTC session and releases any held keys/buttons.
func (ps *PeerSession) Close() {
	ps.stopOnce.Do(func() {
		ps.closed.Store(true)
		ps.cancelDisconnectTimer()
		if ps.hiResTimer != nil {
			ps.hiResTimer.Close()
		}
		close(ps.stopCh)
		// Close PeerConnection first so no inbound DataChannel callbacks race with teardown.
		if ps.pc != nil {
			_ = ps.pc.Close()
		}
		ps.injector.ReleaseAllKeys()
		if ps.privacy != nil && ps.privacy.Enabled() {
			if err := ExecutePowerAction("lock"); err != nil {
				log.Printf("[privacy:%s] lock on disconnect failed: %v", ps.sessionID, err)
			} else {
				log.Printf("[privacy:%s] locked workstation on disconnect", ps.sessionID)
				deadline := time.Now().Add(1500 * time.Millisecond)
				for time.Now().Before(deadline) {
					if IsSessionLocked() {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
			ps.privacy.Close()
		} else if ps.privacy != nil {
			ps.privacy.Close()
		}
		if ps.displayCtrl != nil {
			_ = ps.displayCtrl.Restore()
		}
		if ps.gamepad != nil {
			ps.gamepad.Close()
		}
		ps.clipMu.Lock()
		cw := ps.clipWatch
		ps.clipWatch = nil
		ps.clipMu.Unlock()
		if cw != nil {
			cw.Close()
		}
		if ps.fileMgr != nil {
			ps.fileMgr.Close()
		}
		if ps.audioCap != nil {
			ps.audioCap.Close()
		}
		log.Printf("[rtc:%s] closed", ps.sessionID)
	})
}

// FileOnlyPeerSession owns a lightweight WebRTC connection carrying only the "file" DataChannel.
type FileOnlyPeerSession struct {
	sessionID string
	fileMgr   *FileManager
	sendSig   func(proto.SignalMsg) error
	pc        *webrtc.PeerConnection
	fileDC    *webrtc.DataChannel

	disconnectMu    sync.Mutex
	disconnectTimer *time.Timer
	stopOnce        sync.Once
	closed          atomic.Bool
}

// SessionID returns the signaling session identifier for this FileOnlyPeerSession.
func (ps *FileOnlyPeerSession) SessionID() string {
	return ps.sessionID
}

// NewFileOnlyPeerSession creates a file-transfer-only WebRTC session without video/audio capture or input control.
func NewFileOnlyPeerSession(
	sessionID string,
	iceServers []proto.ICEServer,
	fileOpts FileManagerOptions,
	sendSig func(proto.SignalMsg) error,
	onClose func(sessionID string),
) (*FileOnlyPeerSession, error) {
	se := webrtc.SettingEngine{}
	if tn, terr := newTunedUDPNet(udpSocketBufferBytes); terr == nil {
		se.SetNet(tn)
	}
	api := webrtc.NewAPI(webrtc.WithSettingEngine(se))

	var webrtcICE []webrtc.ICEServer
	for _, s := range iceServers {
		webrtcICE = append(webrtcICE, webrtc.ICEServer{
			URLs:       s.URLs,
			Username:   s.Username,
			Credential: s.Credential,
		})
	}

	pc, err := api.NewPeerConnection(webrtc.Configuration{
		ICEServers:   webrtcICE,
		BundlePolicy: webrtc.BundlePolicyMaxBundle,
	})
	if err != nil {
		return nil, fmt.Errorf("new file peer connection: %w", err)
	}

	ps := &FileOnlyPeerSession{
		sessionID: sessionID,
		sendSig:   sendSig,
		pc:        pc,
	}
	initOK := false
	defer func() {
		if !initOK {
			ps.Close()
		}
	}()

	orderedTrue := true
	fileDC, err := pc.CreateDataChannel("file", &webrtc.DataChannelInit{
		Ordered: &orderedTrue,
	})
	if err != nil {
		return nil, err
	}
	ps.fileDC = fileDC
	tr := &dcFileTransport{dc: fileDC, lowCh: make(chan struct{})}
	fileDC.SetBufferedAmountLowThreshold(256 * 1024)
	fileDC.OnBufferedAmountLow(func() {
		tr.signalLow()
	})
	ps.fileMgr = NewFileManagerWithOptions(tr, fileOpts)
	fileDC.OnMessage(func(msg webrtc.DataChannelMessage) {
		if msg.IsString {
			ps.fileMgr.HandleText(msg.Data)
		} else {
			ps.fileMgr.HandleBinary(msg.Data)
		}
	})

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		raw, err := json.Marshal(c.ToJSON())
		if err != nil {
			return
		}
		_ = ps.sendSig(proto.SignalMsg{
			Type:      proto.MsgICE,
			SessionID: sessionID,
			Candidate: raw,
		})
	})

	var notifyCloseOnce sync.Once
	notifyClose := func() {
		if onClose == nil {
			return
		}
		notifyCloseOnce.Do(func() {
			onClose(sessionID)
		})
	}

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		log.Printf("[file-rtc:%s] state=%s", sessionID, state.String())
		switch state {
		case webrtc.PeerConnectionStateConnected:
			ps.cancelDisconnectTimer()
		case webrtc.PeerConnectionStateDisconnected:
			ps.startDisconnectTimer(disconnectGracePeriod, func() {
				ps.Close()
				notifyClose()
			})
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			ps.cancelDisconnectTimer()
			ps.Close()
			notifyClose()
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		return nil, err
	}
	if err := sendSig(proto.SignalMsg{
		Type:      proto.MsgOffer,
		SessionID: sessionID,
		SDP:       offer.SDP,
	}); err != nil {
		return nil, err
	}

	initOK = true
	return ps, nil
}

func (ps *FileOnlyPeerSession) SetAnswer(sdp string) error {
	return ps.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  sdp,
	})
}

func (ps *FileOnlyPeerSession) AddICE(raw json.RawMessage) error {
	var init webrtc.ICECandidateInit
	if err := json.Unmarshal(raw, &init); err != nil {
		return err
	}
	return ps.pc.AddICECandidate(init)
}

func (ps *FileOnlyPeerSession) startDisconnectTimer(grace time.Duration, onTimeout func()) {
	ps.disconnectMu.Lock()
	defer ps.disconnectMu.Unlock()
	if ps.closed.Load() {
		return
	}
	if ps.disconnectTimer != nil {
		ps.disconnectTimer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(grace, func() {
		ps.disconnectMu.Lock()
		active := ps.disconnectTimer == timer && !ps.closed.Load()
		if active {
			ps.disconnectTimer = nil
		}
		ps.disconnectMu.Unlock()
		if active && onTimeout != nil {
			onTimeout()
		}
	})
	ps.disconnectTimer = timer
}

func (ps *FileOnlyPeerSession) cancelDisconnectTimer() {
	ps.disconnectMu.Lock()
	defer ps.disconnectMu.Unlock()
	if ps.disconnectTimer != nil {
		ps.disconnectTimer.Stop()
		ps.disconnectTimer = nil
	}
}

// Close tears down the file-only WebRTC session.
func (ps *FileOnlyPeerSession) Close() {
	ps.stopOnce.Do(func() {
		ps.closed.Store(true)
		ps.cancelDisconnectTimer()
		if ps.pc != nil {
			_ = ps.pc.Close()
		}
		if ps.fileMgr != nil {
			ps.fileMgr.Close()
		}
		log.Printf("[file-rtc:%s] closed", ps.sessionID)
	})
}

type dcFileTransport struct {
	dc    *webrtc.DataChannel
	mu    sync.Mutex
	lowCh chan struct{}
}

func (t *dcFileTransport) signalLow() {
	t.mu.Lock()
	close(t.lowCh)
	t.lowCh = make(chan struct{})
	t.mu.Unlock()
}

func (t *dcFileTransport) SendText(s string) error {
	return t.dc.SendText(s)
}

func (t *dcFileTransport) SendBinary(b []byte) error {
	return t.dc.Send(b)
}

func (t *dcFileTransport) BufferedAmount() uint64 {
	return t.dc.BufferedAmount()
}

func (t *dcFileTransport) WaitLowBuffer(cancel <-chan struct{}) bool {
	if t.dc.BufferedAmount() <= 256*1024 {
		return true
	}
	t.mu.Lock()
	ch := t.lowCh
	t.mu.Unlock()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-cancel:
		return false
	case <-timer.C:
		return true
	}
}
