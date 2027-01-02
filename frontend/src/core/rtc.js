// WebSocket signaling + WebRTC session manager for PlumeDesk.

const INPUT_MOUSE_ABS = 0x01;
const INPUT_MOUSE_REL = 0x02;
const INPUT_MOUSE_WHEEL = 0x03;
const INPUT_GAMEPAD = 0x04;
const INPUT_CURSOR_POS = 0x05;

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
    this.sessionPurpose = '';
    this.iceServers = [];
    this.statsTimer = null;
    this.pingTimer = null;
    this.wsPingTimer = null;
    this.lastBytes = 0;
    this.lastStatsTime = 0;
    this.lastPacketsRecv = 0;
    this.lastPacketsLost = 0;
    this.rttMs = 0;
    this.hostInfo = {};
    this.remoteStream = null;
    this._manualClose = false;
    this._authenticated = false;
    this._sessionRequested = false;
    this._sessionEpoch = 0;
    this._pendingIce = new Map();
    this._recentStoppedSessionIDs = new Set();
    this._lastPassword = '';
    this._serverUrl = '';
    this._allowAutoReconnect = true;
    this._reconnectTimer = null;
    this._reconnectDelayMs = 1500;
    this._lastWSActivityTs = 0;
    this._refreshFallbackTimer = null;
    this._mouseBuf = new ArrayBuffer(5);
    this._mouseDV = new DataView(this._mouseBuf);
    this._padBuf = new ArrayBuffer(14);
    this._padDV = new DataView(this._padBuf);
  }

  connectWS(token, totp = '', opts = {}) {
    if (this._reconnectTimer) {
      clearTimeout(this._reconnectTimer);
      this._reconnectTimer = null;
    }
    this._clearRefreshFallback();
    this.stopSession(false);
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      old.onopen = null;
      old.onmessage = null;
      old.onerror = null;
      old.onclose = null;
      try { old.close(); } catch {}
    }
    this._manualClose = false;
    this._authenticated = false;
    this._lastPassword = token;
    if (opts.serverUrl !== undefined) {
      this._serverUrl = opts.serverUrl;
    }
    this._allowAutoReconnect = opts.allowReconnect !== false && !totp;

    const url = buildWSUrl(this._serverUrl);
    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      if (this.ws !== ws) return;
      this._lastWSActivityTs = Date.now();
      this.h.onWSState?.('open');
      const auth = { type: 'auth', token, role: 'client' };
      if (totp) auth.totp = totp;
      this.sendSignal(auth);
    };

    ws.onmessage = (ev) => {
      if (this.ws !== ws) return;
      this._lastWSActivityTs = Date.now();
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }
      Promise.resolve(this._handleSignal(msg)).catch((err) => {
        console.warn('handleSignal failed', err);
        this.h.onError?.(err instanceof Error ? err.message : '信令处理异常');
      });
    };

    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      this._stopWSPing();
      const hadSession = Boolean(this.pc || this._sessionRequested || this.sessionID);
      this.stopSession(false);
      if (hadSession) {
        this.h.onSessionStopped?.('信令连接已断开');
      }
      if (!this._manualClose && this._allowAutoReconnect && this._lastPassword) {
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
      if (this.ws !== ws) return;
      this.h.onWSState?.('error');
    };
  }

  updateToken(token) {
    this._lastPassword = token || '';
  }

  _clearRefreshFallback() {
    if (this._refreshFallbackTimer) {
      clearTimeout(this._refreshFallbackTimer);
      this._refreshFallbackTimer = null;
    }
  }

  _startWSPing() {
    this._stopWSPing();
    this.wsPingTimer = setInterval(() => {
      if (this.ws && this.ws.readyState === WebSocket.OPEN) {
        if (this._lastWSActivityTs > 0 && Date.now() - this._lastWSActivityTs > 35000) {
          this._reconnectDelayMs = 800;
          try { this.ws.close(); } catch {}
          return;
        }
        this.sendSignal({ type: 'ping' });
      }
    }, 15000);
  }

  _hasActiveSession() {
    return Boolean(this.pc || this._sessionRequested || this.sessionID);
  }

  refreshDevices() {
    if (!this._lastPassword) return false;
    this._clearRefreshFallback();
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !this._authenticated) {
      if (this._hasActiveSession()) return false;
      this.connectWS(this._lastPassword, '', { allowReconnect: true, serverUrl: this._serverUrl });
      return true;
    }
    this.sendSignal({ type: 'device_list' });
    this.sendSignal({ type: 'ping' });
    // Fallback reconnect for half-open sockets or older servers that do not reply to MsgDeviceList.
    this._refreshFallbackTimer = setTimeout(() => {
      this._refreshFallbackTimer = null;
      if (!this._manualClose && this._lastPassword && !this._hasActiveSession()) {
        this._reconnectDelayMs = 800;
        this.connectWS(this._lastPassword, '', { allowReconnect: true, serverUrl: this._serverUrl });
      }
    }, 1500);
    return true;
  }

  ensureAliveAndRefresh() {
    if (!this._lastPassword || this._manualClose) return;
    if (this._hasActiveSession()) {
      if (this.ws && this.ws.readyState === WebSocket.OPEN && this._authenticated) {
        this.sendSignal({ type: 'device_list' });
        this.sendSignal({ type: 'ping' });
      }
      return;
    }
    const stale = this._lastWSActivityTs > 0 && Date.now() - this._lastWSActivityTs > 20000;
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN || !this._authenticated || stale) {
      this._reconnectDelayMs = 800;
      this.connectWS(this._lastPassword, '', { allowReconnect: true, serverUrl: this._serverUrl });
      return;
    }
    this.refreshDevices();
  }

  _stopWSPing() {
    if (this.wsPingTimer) {
      clearInterval(this.wsPingTimer);
      this.wsPingTimer = null;
    }
  }

  closeWS() {
    this._manualClose = true;
    this._authenticated = false;
    this._stopWSPing();
    this._clearRefreshFallback();
    if (this._reconnectTimer) {
      clearTimeout(this._reconnectTimer);
      this._reconnectTimer = null;
    }
    this.stopSession(false);
    this._pendingIce.clear();
    if (this.ws) {
      const ws = this.ws;
      this.ws = null;
      ws.onopen = null;
      ws.onmessage = null;
      ws.onerror = null;
      ws.onclose = null;
      try { ws.close(); } catch {}
    }
  }

  sendSignal(msg) {
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(JSON.stringify(msg));
    }
  }

  _rememberStoppedSession(sid) {
    if (!sid) return;
    this._recentStoppedSessionIDs.add(sid);
    if (this._recentStoppedSessionIDs.size > 20) {
      const first = this._recentStoppedSessionIDs.values().next().value;
      if (first !== undefined) this._recentStoppedSessionIDs.delete(first);
    }
  }

  _queuePendingIce(sid, candidate) {
    const key = sid || '';
    let list = this._pendingIce.get(key);
    if (!list) {
      if (this._pendingIce.size >= 8) {
        const oldest = this._pendingIce.keys().next().value;
        if (oldest !== undefined) this._pendingIce.delete(oldest);
      }
      list = [];
      this._pendingIce.set(key, list);
    }
    if (list.length >= 64) {
      list.shift();
    }
    list.push(candidate);
  }

  _takePendingIce(sid) {
    const out = [];
    if (sid && this._pendingIce.has(sid)) {
      out.push(...this._pendingIce.get(sid));
      this._pendingIce.delete(sid);
    }
    if (this._pendingIce.has('')) {
      out.push(...this._pendingIce.get(''));
      this._pendingIce.delete('');
    }
    return out;
  }

  async _handleSignal(msg) {
    switch (msg.type) {
      case 'auth_ok':
        this._authenticated = true;
        this._reconnectDelayMs = 1500;
        this.iceServers = msg.ice_servers || [];
        this._startWSPing();
        this.h.onAuthOK?.(msg);
        break;
      case 'pong':
        break;
      case 'auth_err':
        this._allowAutoReconnect = false;
        this._authenticated = false;
        this._stopWSPing();
        if (this._reconnectTimer) {
          clearTimeout(this._reconnectTimer);
          this._reconnectTimer = null;
        }
        this.h.onAuthErr?.(msg.message || '认证失败', msg);
        break;
      case 'device_list':
        this._clearRefreshFallback();
        this.h.onDevices?.(msg.devices || []);
        break;
      case 'offer':
        this._handleOffer(msg).catch((err) => {
          console.warn('handleOffer failed', err);
          this.stopSession(Boolean(this.sessionID));
          this.h.onError?.(`建立连接失败：${err instanceof Error ? err.message : '协商异常'}`);
        });
        break;
      case 'ice':
        if (msg.candidate) {
          const msgSid = msg.session_id || '';
          if (msgSid && this.sessionID && msgSid !== this.sessionID) {
            break;
          }
          if (msgSid && this._recentStoppedSessionIDs.has(msgSid)) {
            break;
          }
          if (this.pc && this.pc.remoteDescription && (!msgSid || msgSid === this.sessionID)) {
            try {
              await this.pc.addIceCandidate(msg.candidate);
            } catch (e) {
              console.warn('addIceCandidate failed', e);
            }
          } else {
            this._queuePendingIce(msgSid, msg.candidate);
          }
        }
        break;
      case 'session_stop': {
        const msgSid = msg.session_id || '';
        if (msgSid) {
          if (this.sessionID && msgSid !== this.sessionID) {
            break;
          }
          if (!this.sessionID && (!this._sessionRequested || this._recentStoppedSessionIDs.has(msgSid))) {
            break;
          }
        } else if (!this.pc && !this._sessionRequested && !this.sessionID) {
          break;
        }
        const reason = msg.message || '连接已断开';
        this.stopSession(false);
        this.h.onSessionStopped?.(reason);
        break;
      }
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
    this._sessionEpoch++;
    this._sessionRequested = true;
    this.sessionID = '';
    this.currentDeviceID = deviceID;
    this.requestedCodec = opts.codec === 'h265' ? 'h265' : 'h264';
    this.sessionPurpose = opts.purpose === 'file' ? 'file' : '';
    const payload = { type: 'session_start', target_id: deviceID, codec: this.requestedCodec };
    if (this.sessionPurpose) {
      payload.purpose = this.sessionPurpose;
    }
    if (opts.force) {
      payload.force = true;
    }
    this.sendSignal(payload);
  }

  stopSession(notifyServer = true, opts = {}) {
    const prevSID = this.sessionID;
    const wasRequested = this._sessionRequested;
    this._sessionRequested = false;
    this._sessionEpoch++;
    if (prevSID) {
      this._rememberStoppedSession(prevSID);
    }
    if (this.statsTimer) {
      clearTimeout(this.statsTimer);
      this.statsTimer = null;
    }
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
    if (notifyServer && (prevSID || wasRequested)) {
      this.sendSignal({ type: 'session_stop', session_id: prevSID || '' });
    }
    if (this.inputDC) {
      this.inputDC.onopen = null;
      this.inputDC.onclose = null;
      this.inputDC.onmessage = null;
      try { this.inputDC.close(); } catch {}
      this.inputDC = null;
    }
    if (this.ctrlDC) {
      this.ctrlDC.onopen = null;
      this.ctrlDC.onclose = null;
      this.ctrlDC.onmessage = null;
      try { this.ctrlDC.close(); } catch {}
      this.ctrlDC = null;
    }
    if (this.fileDC) {
      this.fileDC.onopen = null;
      this.fileDC.onclose = null;
      this.fileDC.onmessage = null;
      this.fileDC.onbufferedamountlow = null;
      try { this.fileDC.close(); } catch {}
      this.fileDC = null;
      this.h.onFileChannel?.(null);
    }
    if (this.pc) {
      this.pc.onicecandidate = null;
      this.pc.ontrack = null;
      this.pc.ondatachannel = null;
      this.pc.onconnectionstatechange = null;
      try { this.pc.close(); } catch {}
      this.pc = null;
    }
    this.sessionID = '';
    this.sessionPurpose = '';
    if (!opts.preservePendingIce) {
      if (prevSID) this._pendingIce.delete(prevSID);
      this._pendingIce.delete('');
    }
    this.hostInfo = {};
    this.lastBytes = 0;
    this.lastStatsTime = 0;
    this.lastPacketsRecv = 0;
    this.lastPacketsLost = 0;
    this.remoteStream = null;
  }

  async _handleOffer(msg) {
    if (!this._sessionRequested) {
      if (msg.session_id) {
        this.sendSignal({ type: 'session_stop', session_id: msg.session_id });
      }
      return;
    }
    const epoch = this._sessionEpoch;
    const savedRequested = true;
    const savedDevID = this.currentDeviceID;
    const savedCodec = this.requestedCodec;
    const savedPurpose = this.sessionPurpose;
    this.stopSession(false, { preservePendingIce: true });
    this._sessionEpoch = epoch;
    this._sessionRequested = savedRequested;
    this.currentDeviceID = savedDevID;
    this.requestedCodec = savedCodec;
    this.sessionPurpose = savedPurpose;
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

    let pc = null;
    try {
      pc = new RTCPeerConnection({
        iceServers,
        bundlePolicy: 'max-bundle',
        rtcpMuxPolicy: 'require',
      });
      this.pc = pc;

      pc.onicecandidate = (ev) => {
        if (this.pc !== pc) return;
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
        if (this.pc !== pc) return;
        if (ev.receiver && ev.track.kind === 'video') {
          if ('playoutDelayHint' in ev.receiver) {
            try { ev.receiver.playoutDelayHint = 0; } catch {}
          }
          if ('jitterBufferTarget' in ev.receiver) {
            try { ev.receiver.jitterBufferTarget = 0; } catch {}
          }
        }
        if (ev.track.kind === 'video' || ev.track.kind === 'audio') {
          const exists = this.remoteStream.getTracks().some((t) => t.id === ev.track.id);
          if (!exists) {
            this.remoteStream.addTrack(ev.track);
          }
          this.h.onTrack?.(this.remoteStream);
        }
      };

      pc.ondatachannel = (ev) => {
        if (this.pc !== pc) return;
        const ch = ev.channel;
        if (ch.label === 'input') {
          this.inputDC = ch;
          ch.binaryType = 'arraybuffer';
          ch.onmessage = (m) => {
            if (m.data instanceof ArrayBuffer) {
              this._handleInputBinary(m.data);
            }
          };
        } else if (ch.label === 'ctrl') {
          this.ctrlDC = ch;
          ch.onopen = () => {
            if (this.ctrlDC !== ch) return;
            if (this.sessionPurpose === 'file') {
              // Fallback when connected to a legacy host that ignores purpose='file'.
              this.sendAudioEnabled(false);
              this.sendCtrl({ type: 'mode', mode: 'office', fps: 1, bitrate_kbps: 150, auto_bitrate: false });
            } else {
              this.sendCtrl({ type: 'request_idr' });
            }
            this.h.onCtrlOpen?.();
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
        if (this.pc !== pc) return;
        const st = pc.connectionState;
        this.h.onRTCState?.(st);
        if (st === 'connected') {
          if (this.sessionPurpose !== 'file') {
            this._startStats(pc, epoch);
          }
        } else if (st === 'failed') {
          this.stopSession(true);
          this.h.onSessionStopped?.('P2P/中继连接失败');
        } else if (st === 'closed') {
          this.h.onSessionStopped?.('连接已关闭');
        }
      };

      await pc.setRemoteDescription({ type: 'offer', sdp: msg.sdp });
      if (!this._sessionRequested || this._sessionEpoch !== epoch || this.pc !== pc) {
        return;
      }
      const queued = this._takePendingIce(this.sessionID);
      if (queued.length > 0) {
        for (const cand of queued) {
          try {
            await pc.addIceCandidate(cand);
          } catch (e) {
            console.warn('flush addIceCandidate failed', e);
          }
        }
      }
      const answer = await pc.createAnswer();
      if (!this._sessionRequested || this._sessionEpoch !== epoch || this.pc !== pc) {
        return;
      }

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
      if (!this._sessionRequested || this._sessionEpoch !== epoch || this.pc !== pc) {
        return;
      }

      this.sendSignal({
        type: 'answer',
        session_id: this.sessionID,
        sdp: answer.sdp,
      });
    } catch (err) {
      if (this._sessionEpoch === epoch) {
        this.stopSession(Boolean(this.sessionID));
        this.h.onError?.(`建立连接失败：${err instanceof Error ? err.message : 'SDP 协商失败'}`);
      } else if (pc) {
        try { pc.close(); } catch {}
      }
    }
  }

  _handleInputBinary(buf) {
    if (buf.byteLength < 5) return;
    const dv = new DataView(buf);
    if (dv.getUint8(0) === INPUT_CURSOR_POS) {
      const nx = Math.max(0, Math.min(1, dv.getUint16(1, true) / 65535));
      const ny = Math.max(0, Math.min(1, dv.getUint16(3, true) / 65535));
      this.h.onCursor?.(undefined, nx, ny);
    }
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
        privacyMode: msg.privacy_mode || this.hostInfo.privacyMode,
        privacyFit: msg.privacy_fit || this.hostInfo.privacyFit,
        privacyHasImage: typeof msg.privacy_has_image === 'boolean' ? msg.privacy_has_image : this.hostInfo.privacyHasImage,
        virtualDisplay: typeof msg.virtual_display === 'boolean' ? msg.virtual_display : this.hostInfo.virtualDisplay,
        screenLocked: typeof msg.screen_locked === 'boolean' ? msg.screen_locked : this.hostInfo.screenLocked,
        unlockConfigured: typeof msg.unlock_configured === 'boolean' ? msg.unlock_configured : this.hostInfo.unlockConfigured,
        autoUnlock: typeof msg.auto_unlock === 'boolean' ? msg.auto_unlock : this.hostInfo.autoUnlock,
        secureDesktopOK: typeof msg.secure_desktop_ok === 'boolean' ? msg.secure_desktop_ok : this.hostInfo.secureDesktopOK,
      };
      this.h.onHostInfo?.(this.hostInfo);
    } else if (msg.type === 'unlock_result') {
      this.h.onUnlockResult?.({ ok: Boolean(msg.ok), message: msg.message || '' });
    } else if (msg.type === 'cursor') {
      const nx = typeof msg.x === 'number' ? Math.max(0, Math.min(1, msg.x / 65535)) : undefined;
      const ny = typeof msg.y === 'number' ? Math.max(0, Math.min(1, msg.y / 65535)) : undefined;
      this.h.onCursor?.(msg.cursor || 'default', nx, ny);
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

  _startStats(pc = this.pc, epoch = this._sessionEpoch) {
    if (this.statsTimer) {
      clearTimeout(this.statsTimer);
      this.statsTimer = null;
    }
    if (!pc) return;
    this.lastBytes = 0;
    this.lastStatsTime = performance.now();

    const poll = async () => {
      this.statsTimer = null;
      if (this.pc !== pc || this._sessionEpoch !== epoch) return;
      try {
        const stats = await pc.getStats();
        if (this.pc !== pc || this._sessionEpoch !== epoch) return;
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
      if (this.pc === pc && this._sessionEpoch === epoch) {
        this.statsTimer = setTimeout(poll, 1000);
      }
    };

    this.statsTimer = setTimeout(poll, 1000);
  }

  sendCtrl(obj) {
    if (this.ctrlDC && this.ctrlDC.readyState === 'open') {
      this.ctrlDC.send(JSON.stringify(obj));
    }
  }

  async sendCtrlWithBackpressure(obj, highWaterMark = 256 * 1024) {
    const dc = this.ctrlDC;
    if (!dc || dc.readyState !== 'open') {
      throw new Error('控制通道未连接');
    }
    if (dc.bufferedAmount > highWaterMark) {
      const lowThreshold = Math.floor(highWaterMark / 2);
      try {
        dc.bufferedAmountLowThreshold = lowThreshold;
      } catch {}
      await new Promise((resolve, reject) => {
        let settled = false;
        let pollTimer = null;
        let timeoutTimer = null;
        const cleanup = () => {
          if (pollTimer) {
            clearInterval(pollTimer);
            pollTimer = null;
          }
          if (timeoutTimer) {
            clearTimeout(timeoutTimer);
            timeoutTimer = null;
          }
          try {
            dc.removeEventListener('bufferedamountlow', onLow);
          } catch {}
        };
        const finishOk = () => {
          if (settled) return;
          settled = true;
          cleanup();
          resolve();
        };
        const finishErr = (err) => {
          if (settled) return;
          settled = true;
          cleanup();
          reject(err);
        };
        const check = () => {
          if (this.ctrlDC !== dc || dc.readyState !== 'open') {
            finishErr(new Error('控制通道已断开'));
            return;
          }
          if (dc.bufferedAmount <= lowThreshold) {
            finishOk();
          }
        };
        const onLow = () => check();
        try {
          dc.addEventListener('bufferedamountlow', onLow);
        } catch {}
        pollTimer = setInterval(check, 30);
        timeoutTimer = setTimeout(() => {
          finishErr(new Error('控制通道发送超时'));
        }, 10000);
        check();
      });
    }
    if (this.ctrlDC !== dc || dc.readyState !== 'open') {
      throw new Error('控制通道已断开');
    }
    dc.send(JSON.stringify(obj));
  }

  _sendInputBytes(buf) {
    if (this.inputDC && this.inputDC.readyState === 'open') {
      this.inputDC.send(buf);
    }
  }

  sendMouseAbs(xNorm, yNorm) {
    const dv = this._mouseDV;
    dv.setUint8(0, INPUT_MOUSE_ABS);
    dv.setUint16(1, clampU16(Math.round(xNorm * 65535)), true);
    dv.setUint16(3, clampU16(Math.round(yNorm * 65535)), true);
    this._sendInputBytes(this._mouseBuf);
  }

  sendMouseAbsReliable(xNorm, yNorm) {
    this.sendCtrl({
      type: 'mouse_move',
      x: clampU16(Math.round(xNorm * 65535)),
      y: clampU16(Math.round(yNorm * 65535)),
    });
  }

  sendMouseRel(dx, dy) {
    const dv = this._mouseDV;
    dv.setUint8(0, INPUT_MOUSE_REL);
    dv.setInt16(1, clampI16(Math.round(dx)), true);
    dv.setInt16(3, clampI16(Math.round(dy)), true);
    this._sendInputBytes(this._mouseBuf);
  }

  sendMouseWheel(dx, dy) {
    const dv = this._mouseDV;
    dv.setUint8(0, INPUT_MOUSE_WHEEL);
    dv.setInt16(1, clampI16(Math.round(dx)), true);
    dv.setInt16(3, clampI16(Math.round(dy)), true);
    this._sendInputBytes(this._mouseBuf);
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

  sendSAS() {
    this.sendCtrl({ type: 'sas' });
  }

  sendUnlockNow(secret = '', save = false, autoUnlock = undefined) {
    const msg = { type: 'unlock_now' };
    if (secret) msg.text = secret;
    if (save) msg.save = true;
    if (typeof autoUnlock === 'boolean') msg.auto_unlock = autoUnlock;
    this.sendCtrl(msg);
  }

  sendUnlockConfig({ secret = '', autoUnlock = undefined, clear = false } = {}) {
    const msg = { type: 'unlock_config' };
    if (clear) {
      msg.clear = true;
    } else {
      if (secret) msg.text = secret;
      if (typeof autoUnlock === 'boolean') msg.auto_unlock = autoUnlock;
    }
    this.sendCtrl(msg);
  }

  sendGamepadState(index, buttons, lt, rt, lx, ly, rx, ry) {
    const dv = this._padDV;
    dv.setUint8(0, INPUT_GAMEPAD);
    dv.setUint8(1, Math.max(0, Math.min(3, index | 0)));
    dv.setUint16(2, buttons & 0xFFFF, true);
    dv.setUint8(4, Math.max(0, Math.min(255, lt | 0)));
    dv.setUint8(5, Math.max(0, Math.min(255, rt | 0)));
    dv.setInt16(6, clampI16(Math.round(lx)), true);
    dv.setInt16(8, clampI16(Math.round(ly)), true);
    dv.setInt16(10, clampI16(Math.round(rx)), true);
    dv.setInt16(12, clampI16(Math.round(ry)), true);
    this._sendInputBytes(this._padBuf);
  }
}

function clampU16(v) {
  return Math.max(0, Math.min(65535, v));
}

function clampI16(v) {
  return Math.max(-32768, Math.min(32767, v));
}
