// WebSocket signaling + WebRTC session manager for PlumeDesk.

const INPUT_MOUSE_ABS = 0x01;
const INPUT_MOUSE_REL = 0x02;
const INPUT_MOUSE_WHEEL = 0x03;
const INPUT_GAMEPAD = 0x04;

export function supportsWebRTCH265() {
  try {
    const caps = RTCRtpReceiver?.getCapabilities?.('video');
    if (!caps || !Array.isArray(caps.codecs)) return false;
    return caps.codecs.some((c) => c.mimeType?.toLowerCase() === 'video/h265');
  } catch {
    return false;
  }
}

export function buildWSUrl(serverUrl) {
  const raw = String(serverUrl || '').trim();
  if (!raw) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${proto}//${location.host}/ws`;
  }
  const normalized = raw.replace(/\/+$/, '');
  if (/^wss?:\/\//i.test(normalized)) {
    return normalized.endsWith('/ws') ? normalized : `${normalized}/ws`;
  }
  if (/^https:\/\//i.test(normalized)) {
    return `${normalized.replace(/^https:/i, 'wss:')}/ws`;
  }
  if (/^http:\/\//i.test(normalized)) {
    return `${normalized.replace(/^http:/i, 'ws:')}/ws`;
  }
  return `ws://${normalized}/ws`;
}

export class PlumeClient {
  constructor(handlers) {
    this.h = handlers;
    this.ws = null;
    this.pc = null;
    this.inputDC = null;
    this.ctrlDC = null;
    this.fileDC = null;
    this.sessionID = '';
    this.currentDeviceID = '';
    this.requestedCodec = 'h264';
    this.iceServers = [];
    this.statsTimer = null;
    this.pingTimer = null;
    this.lastBytes = 0;
    this.lastStatsTime = 0;
    this.lastPacketsRecv = 0;
    this.lastPacketsLost = 0;
    this.rttMs = 0;
    this.hostInfo = {};
    this.remoteStream = null;
    this._manualClose = false;
    this._authenticated = false;
    this._lastPassword = '';
    this._serverUrl = '';
    this._allowAutoReconnect = true;
    this._reconnectTimer = null;
    this._reconnectDelayMs = 1500;
  }

  connectWS(token, totp = '', opts = {}) {
    if (this._reconnectTimer) {
      clearTimeout(this._reconnectTimer);
      this._reconnectTimer = null;
    }
    this.stopSession(false);
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      old.onclose = null;
      try { old.close(); } catch {}
    }
    this._manualClose = false;
    this._lastPassword = token;
    if (opts.serverUrl !== undefined) {
      this._serverUrl = opts.serverUrl;
    }
    this._allowAutoReconnect = opts.allowReconnect !== false && !totp;

    const url = buildWSUrl(this._serverUrl);
    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      this.h.onWSState?.('open');
      const auth = { type: 'auth', token, role: 'client' };
      if (totp) auth.totp = totp;
      this.sendSignal(auth);
    };

    ws.onmessage = (ev) => {
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }
      this._handleSignal(msg);
    };

    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this.stopSession(false);
      if (!this._manualClose && this._authenticated && this._allowAutoReconnect && this._lastPassword) {
        this.h.onWSState?.('reconnecting');
        const delay = this._reconnectDelayMs;
        this._reconnectDelayMs = Math.min(15000, Math.round(this._reconnectDelayMs * 1.8));
        this._reconnectTimer = setTimeout(() => {
          this._reconnectTimer = null;
          if (!this._manualClose) {
            this.connectWS(this._lastPassword, '', { allowReconnect: true, serverUrl: this._serverUrl });
          }
        }, delay);
      } else {
        this.h.onWSState?.('closed');
      }
    };

    ws.onerror = () => {
      this.h.onWSState?.('error');
    };
  }

  closeWS() {
    this._manualClose = true;
    this._authenticated = false;
    if (this._reconnectTimer) {
      clearTimeout(this._reconnectTimer);
      this._reconnectTimer = null;
    }
    this.stopSession(false);
    if (this.ws) {
      const ws = this.ws;
      this.ws = null;
      ws.onclose = null;
      ws.close();
    }
  }

  sendSignal(msg) {
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(JSON.stringify(msg));
    }
  }

  async _handleSignal(msg) {
    switch (msg.type) {
      case 'auth_ok':
        this._authenticated = true;
        this._reconnectDelayMs = 1500;
        this.iceServers = msg.ice_servers || [];
        this.h.onAuthOK?.(msg);
        break;
      case 'auth_err':
        this._allowAutoReconnect = false;
        this._authenticated = false;
        if (this._reconnectTimer) {
          clearTimeout(this._reconnectTimer);
          this._reconnectTimer = null;
        }
        this.h.onAuthErr?.(msg.message || '认证失败', msg);
        break;
      case 'device_list':
        this.h.onDevices?.(msg.devices || []);
        break;
      case 'offer':
        await this._handleOffer(msg);
        break;
      case 'ice':
        if (this.pc && msg.candidate) {
          try {
            await this.pc.addIceCandidate(msg.candidate);
          } catch (e) {
            console.warn('addIceCandidate failed', e);
          }
        }
        break;
      case 'session_stop':
        this.h.onSessionStopped?.(msg.message || '连接已断开');
        this.stopSession(false);
        break;
      case 'wol_result':
        this.h.onWOLResult?.(msg);
        break;
      case 'error':
        this.h.onError?.(msg.message || '发生错误', msg);
        break;
    }
  }

  sendWOL(deviceID, macAddress) {
    this.sendSignal({ type: 'wol', device_id: deviceID || '', mac_address: macAddress || '' });
  }

  startSession(deviceID, opts = {}) {
    this.stopSession(false);
    this.sessionID = '';
    this.currentDeviceID = deviceID;
    this.requestedCodec = opts.codec === 'h265' ? 'h265' : 'h264';
    const payload = { type: 'session_start', target_id: deviceID, codec: this.requestedCodec };
    if (opts.force) {
      payload.force = true;
    }
    this.sendSignal(payload);
  }

  stopSession(notifyServer = true) {
    if (this.statsTimer) {
      clearInterval(this.statsTimer);
      this.statsTimer = null;
    }
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
    if (notifyServer && this.sessionID) {
      this.sendSignal({ type: 'session_stop', session_id: this.sessionID });
    }
    if (this.inputDC) {
      try { this.inputDC.close(); } catch {}
      this.inputDC = null;
    }
    if (this.ctrlDC) {
      try { this.ctrlDC.close(); } catch {}
      this.ctrlDC = null;
    }
    if (this.fileDC) {
      try { this.fileDC.close(); } catch {}
      this.fileDC = null;
      this.h.onFileChannel?.(null);
    }
    if (this.pc) {
      try { this.pc.close(); } catch {}
      this.pc = null;
    }
    this.sessionID = '';
    this.lastBytes = 0;
    this.lastStatsTime = 0;
    this.lastPacketsRecv = 0;
    this.lastPacketsLost = 0;
    this.remoteStream = null;
  }

  async _handleOffer(msg) {
    this.stopSession(false);
    this.sessionID = msg.session_id || '';
    if (Array.isArray(msg.ice_servers) && msg.ice_servers.length > 0) {
      this.iceServers = msg.ice_servers;
    }

    const iceServers = this.iceServers.map((s) => {
      const cfg = { urls: s.urls };
      if (s.username) cfg.username = s.username;
      if (s.credential) cfg.credential = s.credential;
      return cfg;
    });

    const pc = new RTCPeerConnection({
      iceServers,
      bundlePolicy: 'max-bundle',
      rtcpMuxPolicy: 'require',
    });
    this.pc = pc;

    pc.onicecandidate = (ev) => {
      if (ev.candidate && this.sessionID) {
        this.sendSignal({
          type: 'ice',
          session_id: this.sessionID,
          candidate: ev.candidate.toJSON(),
        });
      }
    };

    this.remoteStream = new MediaStream();
    pc.ontrack = (ev) => {
      if (ev.track.kind === 'video' || ev.track.kind === 'audio') {
        const exists = this.remoteStream.getTracks().some((t) => t.id === ev.track.id);
        if (!exists) {
          this.remoteStream.addTrack(ev.track);
        }
        this.h.onTrack?.(this.remoteStream);
      }
    };

    pc.ondatachannel = (ev) => {
      const ch = ev.channel;
      if (ch.label === 'input') {
        this.inputDC = ch;
        ch.binaryType = 'arraybuffer';
      } else if (ch.label === 'ctrl') {
        this.ctrlDC = ch;
        ch.onopen = () => {
          this.sendCtrl({ type: 'request_idr' });
          this._startPing();
        };
        ch.onmessage = (m) => {
          try {
            const c = JSON.parse(m.data);
            this._handleCtrl(c);
          } catch {}
        };
      } else if (ch.label === 'file') {
        this.fileDC = ch;
        this.h.onFileChannel?.(ch);
      }
    };

    pc.onconnectionstatechange = () => {
      const st = pc.connectionState;
      this.h.onRTCState?.(st);
      if (st === 'connected') {
        this._startStats();
      } else if (st === 'failed' || st === 'closed') {
        this.h.onSessionStopped?.(st === 'failed' ? 'P2P/中继连接失败' : '连接已关闭');
      }
    };

    await pc.setRemoteDescription({ type: 'offer', sdp: msg.sdp });
    const answer = await pc.createAnswer();

    if (this.requestedCodec === 'h265' && !/a=rtpmap:\d+\s+H265\/90000/i.test(answer.sdp)) {
      const devID = this.currentDeviceID;
      this.stopSession(true);
      this.h.onCodecFallback?.('h264');
      if (devID) {
        this.startSession(devID, { codec: 'h264' });
      }
      return;
    }

    await pc.setLocalDescription(answer);

    this.sendSignal({
      type: 'answer',
      session_id: this.sessionID,
      sdp: answer.sdp,
    });
  }

  _handleCtrl(msg) {
    if (msg.type === 'pong') {
      if (msg.ts) {
        this.rttMs = Math.max(0, Date.now() - msg.ts);
      }
      this.hostInfo = {
        encoder: msg.encoder || this.hostInfo.encoder,
        codec: msg.codec || this.hostInfo.codec,
        hevcSupported: typeof msg.hevc_supported === 'boolean' ? msg.hevc_supported : this.hostInfo.hevcSupported,
        width: msg.width || this.hostInfo.width,
        height: msg.height || this.hostInfo.height,
        fps: msg.cur_fps ?? this.hostInfo.fps,
        monitorIndex: typeof msg.monitor_index === 'number' ? msg.monitor_index : this.hostInfo.monitorIndex,
        scaleHeight: typeof msg.scale_height === 'number' ? msg.scale_height : this.hostInfo.scaleHeight,
        monitors: Array.isArray(msg.monitors) ? msg.monitors : this.hostInfo.monitors,
        actualKbps: msg.actual_kbps || this.hostInfo.actualKbps,
        audioAvailable: typeof msg.audio_available === 'boolean' ? msg.audio_available : this.hostInfo.audioAvailable,
        audioEnabled: typeof msg.audio_enabled === 'boolean' ? msg.audio_enabled : this.hostInfo.audioEnabled,
        gamepadAvailable: typeof msg.gamepad_available === 'boolean' ? msg.gamepad_available : this.hostInfo.gamepadAvailable,
        gamepadActive: typeof msg.gamepad_active === 'boolean' ? msg.gamepad_active : this.hostInfo.gamepadActive,
        privacyEnabled: typeof msg.privacy_enabled === 'boolean' ? msg.privacy_enabled : this.hostInfo.privacyEnabled,
        virtualDisplay: typeof msg.virtual_display === 'boolean' ? msg.virtual_display : this.hostInfo.virtualDisplay,
      };
      this.h.onHostInfo?.(this.hostInfo);
    } else if (msg.type === 'cursor') {
      this.h.onCursor?.(msg.cursor || 'default');
    } else if (msg.type === 'clipboard_data') {
      this.h.onClipboardData?.(msg.text || '', Boolean(msg.auto));
    }
  }

  _startPing() {
    if (this.pingTimer) clearInterval(this.pingTimer);
    this.pingTimer = setInterval(() => {
      this.sendCtrl({ type: 'ping', ts: Date.now() });
    }, 1000);
  }

  _startStats() {
    if (this.statsTimer) clearInterval(this.statsTimer);
    this.lastBytes = 0;
    this.lastStatsTime = performance.now();

    this.statsTimer = setInterval(async () => {
      if (!this.pc) return;
      try {
        const stats = await this.pc.getStats();
        let fps = 0;
        let bytes = 0;
        let packetsRecv = 0;
        let packetsLost = 0;
        let jitterMs = 0;
        let pathType = '';
        let rtt = this.rttMs;
        let width = 0;
        let height = 0;
        const candidates = new Map();

        stats.forEach((s) => {
          if (s.type === 'remote-candidate' || s.type === 'local-candidate') {
            candidates.set(s.id, s);
          }
        });

        stats.forEach((s) => {
          if (s.type === 'inbound-rtp' && s.kind === 'video') {
            bytes = s.bytesReceived || 0;
            fps = s.framesPerSecond || 0;
            width = s.frameWidth || 0;
            height = s.frameHeight || 0;
            packetsRecv = s.packetsReceived || 0;
            packetsLost = s.packetsLost || 0;
            if (typeof s.jitter === 'number') {
              jitterMs = s.jitter * 1000;
            }
          } else if (s.type === 'candidate-pair' && s.state === 'succeeded' && s.nominated) {
            if (typeof s.currentRoundTripTime === 'number' && s.currentRoundTripTime > 0) {
              rtt = Math.round(s.currentRoundTripTime * 1000);
            }
            const local = candidates.get(s.localCandidateId);
            const remote = candidates.get(s.remoteCandidateId);
            if (local?.candidateType === 'relay' || remote?.candidateType === 'relay') {
              pathType = 'TURN';
            } else if (local?.candidateType === 'host' && remote?.candidateType === 'host') {
              pathType = 'LAN P2P';
            } else {
              pathType = 'P2P';
            }
          }
        });

        const now = performance.now();
        const dt = Math.max(0.1, (now - this.lastStatsTime) / 1000);
        const mbps = this.lastBytes > 0 ? Math.max(0, ((bytes - this.lastBytes) * 8) / dt / 1e6) : 0;

        let lossPct = 0;
        if (this.lastPacketsRecv > 0) {
          const dRecv = Math.max(0, packetsRecv - this.lastPacketsRecv);
          const dLost = Math.max(0, packetsLost - this.lastPacketsLost);
          if (dRecv + dLost > 0) {
            lossPct = (dLost / (dRecv + dLost)) * 100;
          }
        }
        this.lastBytes = bytes;
        this.lastStatsTime = now;
        this.lastPacketsRecv = packetsRecv;
        this.lastPacketsLost = packetsLost;

        let health = 'good';
        if (lossPct >= 5 || rtt >= 220 || jitterMs >= 45) {
          health = 'bad';
        } else if (lossPct >= 1.5 || rtt >= 120 || jitterMs >= 25) {
          health = 'warn';
        }

        this.sendCtrl({
          type: 'client_stats',
          loss_pct: Number(lossPct.toFixed(2)),
          jitter_ms: Number(jitterMs.toFixed(1)),
          rtt_ms: rtt,
        });

        this.h.onStats?.({
          rtt,
          fps: Math.round(fps),
          mbps,
          pathType,
          width,
          height,
          lossPct,
          jitterMs,
          health,
        });
      } catch {}
    }, 1000);
  }

  sendCtrl(obj) {
    if (this.ctrlDC && this.ctrlDC.readyState === 'open') {
      this.ctrlDC.send(JSON.stringify(obj));
    }
  }

  _sendInputBytes(buf) {
    if (this.inputDC && this.inputDC.readyState === 'open') {
      this.inputDC.send(buf);
    }
  }

  sendMouseAbs(xNorm, yNorm) {
    const buf = new ArrayBuffer(5);
    const dv = new DataView(buf);
    dv.setUint8(0, INPUT_MOUSE_ABS);
    dv.setUint16(1, clampU16(Math.round(xNorm * 65535)), true);
    dv.setUint16(3, clampU16(Math.round(yNorm * 65535)), true);
    this._sendInputBytes(buf);
  }

  sendMouseRel(dx, dy) {
    const buf = new ArrayBuffer(5);
    const dv = new DataView(buf);
    dv.setUint8(0, INPUT_MOUSE_REL);
    dv.setInt16(1, clampI16(Math.round(dx)), true);
    dv.setInt16(3, clampI16(Math.round(dy)), true);
    this._sendInputBytes(buf);
  }

  sendMouseWheel(dx, dy) {
    const buf = new ArrayBuffer(5);
    const dv = new DataView(buf);
    dv.setUint8(0, INPUT_MOUSE_WHEEL);
    dv.setInt16(1, clampI16(Math.round(dx)), true);
    dv.setInt16(3, clampI16(Math.round(dy)), true);
    this._sendInputBytes(buf);
  }

  sendMouseBtn(button, down, xNorm, yNorm) {
    const msg = { type: 'mouse_btn', button, down };
    if (typeof xNorm === 'number' && typeof yNorm === 'number') {
      msg.x = clampU16(Math.round(xNorm * 65535));
      msg.y = clampU16(Math.round(yNorm * 65535));
    }
    this.sendCtrl(msg);
  }

  sendKey(code, down) {
    this.sendCtrl({ type: 'key', code, down });
  }

  sendAudioEnabled(enabled) {
    this.sendCtrl({ type: 'audio', audio_enabled: Boolean(enabled) });
  }

  sendGamepadState(index, buttons, lt, rt, lx, ly, rx, ry) {
    const buf = new ArrayBuffer(14);
    const dv = new DataView(buf);
    dv.setUint8(0, INPUT_GAMEPAD);
    dv.setUint8(1, Math.max(0, Math.min(3, index | 0)));
    dv.setUint16(2, buttons & 0xFFFF, true);
    dv.setUint8(4, Math.max(0, Math.min(255, lt | 0)));
    dv.setUint8(5, Math.max(0, Math.min(255, rt | 0)));
    dv.setInt16(6, clampI16(Math.round(lx)), true);
    dv.setInt16(8, clampI16(Math.round(ly)), true);
    dv.setInt16(10, clampI16(Math.round(rx)), true);
    dv.setInt16(12, clampI16(Math.round(ry)), true);
    this._sendInputBytes(buf);
  }
}

function clampU16(v) {
  return Math.max(0, Math.min(65535, v));
}

function clampI16(v) {
  return Math.max(-32768, Math.min(32767, v));
}
