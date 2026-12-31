import { PlumeClient, supportsWebRTCH265 } from './rtc.js';
import { PCInputController } from './input_pc.js';
import { TouchInputController } from './input_touch.js';
import { PhysicalGamepadController } from './input_gamepad.js';
import { FileTransferClient, formatBytes } from './file_transfer.js';
import { VirtualGamepadManager } from './keymap_editor.js';

const $ = (id) => document.getElementById(id);

const state = {
  view: 'login',
  mode: 'office',
  fps: 60,
  bitrateMbps: 4,
  autoBitrate: true,
  audioMuted: false,
  volume: 0.85,
  audioAvailable: false,
  autoClip: true,
  lastClipText: '',
  pendingClipText: '',
  monitorIndex: 0,
  scaleHeight: 0,
  codec: 'h264',
  hevcSupported: false,
  gamepadAvailable: null,
  physicalGamepadCount: 0,
  monitorsSig: '',
  touchMode: 'trackpad',
  gamepadOn: false,
  fileParentDir: '',
  password: '',
  totpRequired: false,
  currentDevice: null,
  lastDevices: [],
  activeGroup: 'ALL',
  rotateDismissed: false,
};

const DEVICE_META_KEY = 'plumedesk_device_meta';
const ALLOWED_CURSORS = new Set([
  'default', 'none', 'text', 'wait', 'crosshair', 'n-resize', 'nwse-resize',
  'nesw-resize', 'ew-resize', 'ns-resize', 'move', 'not-allowed', 'pointer',
  'progress', 'help',
]);
function loadDeviceMeta() {
  try {
    return JSON.parse(localStorage.getItem(DEVICE_META_KEY) || '{}') || {};
  } catch {
    return {};
  }
}
function saveDeviceMeta(map) {
  try {
    localStorage.setItem(DEVICE_META_KEY, JSON.stringify(map));
  } catch {}
}
function deviceMetaKey(d) {
  return d.mac_address || d.device_name || d.device_id;
}
function updateOrientationTip() {
  const banner = $('rotate-banner');
  if (!banner) return;
  const shouldShow =
    state.view === 'remote' &&
    isTouchDevice() &&
    !state.rotateDismissed &&
    window.innerHeight > window.innerWidth;
  banner.classList.toggle('hidden', !shouldShow);
}

function showView(name) {
  state.view = name;
  ['login', 'devices', 'remote'].forEach((v) => {
    $(`view-${v}`).classList.toggle('active', v === name);
  });
  if (name === 'remote') {
    touchCtrl.requestWakeLock();
    if (isTouchDevice()) {
      touchCtrl.setMode(state.touchMode);
    }
    updateOrientationTip();
  } else {
    touchCtrl.releaseWakeLock();
    physGamepad.resetAll();
    $('remote-cursor').classList.add('hidden');
    $('rotate-banner')?.classList.add('hidden');
  }
}

function isTouchDevice() {
  return 'ontouchstart' in window || navigator.maxTouchPoints > 0;
}

let toastTimer = null;
function toast(text) {
  const el = $('toast');
  el.textContent = text;
  el.classList.remove('hidden');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => el.classList.add('hidden'), 2200);
}

const client = new PlumeClient({
  onWSState(s) {
    const dot = $('ws-status').querySelector('.dot');
    dot.className = 'dot ' + (s === 'open' ? 'ok' : s === 'error' ? 'err' : '');
    const label = s === 'open' ? '已连接' : s === 'reconnecting' ? '重连中...' : s === 'error' ? '连接错误' : '已断开';
    $('ws-status').lastChild.textContent = label;
    const badge = $('conn-badge');
    badge.textContent = label;
    badge.className = 'badge ' + (s === 'open' ? 'ok' : 'warn');
  },
  onAuthOK() {
    $('login-error').textContent = '';
    if (!state.totpRequired) {
      sessionStorage.setItem('plume_pw', state.password);
    } else {
      sessionStorage.removeItem('plume_pw');
    }
    showView('devices');
  },
  onAuthErr(msg) {
    $('login-error').textContent = msg;
    sessionStorage.removeItem('plume_pw');
    showView('login');
  },
  onDevices(devices) {
    renderDevices(devices);
  },
  onTrack(stream) {
    const video = $('remote-video');
    if (video.srcObject !== stream) {
      video.srcObject = stream;
    }
    video.volume = state.volume;
    video.muted = state.audioMuted;
    video.play().catch(() => {
      video.muted = true;
      state.audioMuted = true;
      updateAudioUI();
      video.play().catch(() => {});
      toast('浏览器限制自动播放声音，请点击右上角 🔇 开启声音');
    });
    $('connecting-overlay').classList.add('hidden');
  },
  onRTCState(st) {
    if (st === 'connecting') {
      $('connecting-text').textContent = '正在打洞直连 / 协商传输通道...';
    } else if (st === 'disconnected') {
      toast('网络波动，正在尝试恢复连接...');
    } else if (st === 'connected') {
      $('connecting-overlay').classList.add('hidden');
    }
  },
  onSessionStopped(reason) {
    if (state.view === 'remote') {
      toast(reason);
      showView('devices');
    }
  },
  onError(msg, raw) {
    const isBusy = raw?.code === 'host_busy' || String(msg || '').includes('设备正在被其他客户端控制');
    if (isBusy && state.currentDevice) {
      if (confirm('该设备正在被其他客户端控制，是否强制接管当前会话？')) {
        connectDevice(state.currentDevice, { force: true });
        return;
      }
      client.stopSession(false);
      showView('devices');
      return;
    }
    if (state.view === 'remote' && !$('connecting-overlay').classList.contains('hidden')) {
      client.stopSession(false);
      showView('devices');
    }
    toast(msg);
  },
  onWOLResult(msg) {
    toast(msg.message || (msg.ok ? '已发送 WOL 唤醒包' : 'WOL 唤醒失败'));
  },
  onHostInfo(info) {
    if (info.encoder) {
      const codecLabel = info.codec === 'h265' ? ' [HEVC]' : '';
      $('info-encoder').textContent = `${info.encoder}${codecLabel}`;
    }
    if (typeof info.hevcSupported === 'boolean') {
      state.hevcSupported = info.hevcSupported;
    }
    if (info.codec && $('select-codec').value !== info.codec) {
      state.codec = info.codec;
      $('select-codec').value = info.codec;
    }
    if (typeof info.gamepadAvailable === 'boolean') {
      state.gamepadAvailable = info.gamepadAvailable;
      updateGamepadUI();
    }
    if (typeof info.privacyEnabled === 'boolean') {
      const chk = $('chk-privacy');
      if (chk) chk.checked = info.privacyEnabled;
    }
    if (typeof info.virtualDisplay === 'boolean') {
      const hint = $('vdd-hint');
      if (hint) {
        hint.textContent = info.virtualDisplay
          ? '已检测到虚拟显示器驱动 (VDD)，可自由匹配手机比例'
          : '未检测到虚拟显示器，分辨率切换受物理屏支持模式限制';
      }
    }
    if (info.width && info.height) $('info-res').textContent = `${info.width}×${info.height}`;
    if (Array.isArray(info.monitors) && info.monitors.length > 0) {
      const sig = JSON.stringify(info.monitors);
      if (sig !== state.monitorsSig) {
        state.monitorsSig = sig;
        const sel = $('select-monitor');
        sel.innerHTML = '';
        for (const m of info.monitors) {
          const opt = document.createElement('option');
          opt.value = String(m.index);
          opt.textContent = `${m.name} (${m.width}×${m.height})`;
          sel.appendChild(opt);
        }
      }
    }
    if (typeof info.monitorIndex === 'number') {
      state.monitorIndex = info.monitorIndex;
      const sel = $('select-monitor');
      if (sel.value !== String(info.monitorIndex)) {
        sel.value = String(info.monitorIndex);
      }
    }
    if (typeof info.scaleHeight === 'number') {
      state.scaleHeight = info.scaleHeight;
      const sel = $('select-scale');
      if (sel.value !== String(info.scaleHeight)) {
        sel.value = String(info.scaleHeight);
      }
    }
    if (info.actualKbps > 0) {
      const actualMbps = info.actualKbps / 1000;
      if (state.autoBitrate && actualMbps < state.bitrateMbps - 0.15) {
        $('bitrate-val').textContent = `${actualMbps.toFixed(1)} / ${state.bitrateMbps} Mbps`;
      } else {
        $('bitrate-val').textContent = `${state.bitrateMbps} Mbps`;
      }
    }
    if (typeof info.audioAvailable === 'boolean') {
      state.audioAvailable = info.audioAvailable;
      updateAudioUI();
    }
  },
  onCursor(shape) {
    const safe = ALLOWED_CURSORS.has(shape) ? shape : 'default';
    $('remote-video').style.cursor = safe;
    touchCtrl.setCursorShape(safe);
  },
  onStats(st) {
    $('stat-rtt').textContent = `${st.rtt} ms`;
    $('stat-fps').textContent = `${st.fps} fps`;
    $('stat-bitrate').textContent = `${st.mbps.toFixed(1)} Mbps`;
    $('stat-loss').textContent = `${(st.lossPct || 0).toFixed(1)}%`;
    const healthDot = $('stat-health');
    healthDot.className = 'health-dot ' + (st.health || 'good');
    const tag = $('stat-link');
    tag.textContent = st.pathType || 'RTC';
    tag.className = 'pill-tag ' + (st.pathType === 'TURN' ? 'turn' : st.pathType ? 'p2p' : '');
    if (st.pathType) $('info-path').textContent = st.pathType;
    if (st.width && st.height) $('info-res').textContent = `${st.width}×${st.height}`;
  },
  async onClipboardData(text, isAuto) {
    state.lastClipText = text;
    try {
      await navigator.clipboard.writeText(text);
      state.pendingClipText = '';
      toast(isAuto ? '已自动同步远端剪贴板' : '已复制远端剪贴板');
    } catch {
      if (isAuto) {
        state.pendingClipText = text;
      } else {
        prompt('远端剪贴板内容：', text);
      }
    }
  },
  onFileChannel(dc) {
    if (dc) {
      fileClient.attachChannel(dc);
    } else {
      fileClient.detachChannel();
    }
  },
  onCodecFallback(fallbackCodec) {
    state.codec = fallbackCodec;
    $('select-codec').value = fallbackCodec;
    toast('当前设备不支持 H.265 硬解，已自动回退 H.264');
  },
});

const fileClient = new FileTransferClient({
  onReady(ready) {
    $('file-status-badge').textContent = ready ? '已就绪' : '等待通道';
  },
  onList(msg) {
    renderFileBrowser(msg);
  },
  onTasks(tasks) {
    renderFileTasks(tasks);
  },
  onToast(text) {
    toast(text);
  },
});

async function tryAutoPushClipboard() {
  if (!state.autoClip || state.view !== 'remote') return;
  try {
    const text = await navigator.clipboard.readText();
    if (text && text !== state.lastClipText) {
      state.lastClipText = text;
      client.sendCtrl({ type: 'clipboard_set', text });
    }
  } catch {}
}

const pcCtrl = new PCInputController(
  $('remote-video'),
  client,
  () => state.view === 'remote' && $('ctrl-drawer').classList.contains('hidden'),
  { onBeforePaste: tryAutoPushClipboard }
);

const touchCtrl = new TouchInputController(
  $('remote-video'),
  $('remote-cursor'),
  client,
  () => state.view === 'remote' && $('ctrl-drawer').classList.contains('hidden') && !state.gamepadOn
);

const gamepadMgr = new VirtualGamepadManager(
  $('gamepad-overlay'),
  $('pad-editor-bar'),
  client,
  toast
);

const physGamepad = new PhysicalGamepadController(
  client,
  () => state.view === 'remote',
  {
    onStateChange(info) {
      state.physicalGamepadCount = info.count || 0;
      updateGamepadUI();
      if (info.event === 'connected') {
        toast(`已识别物理手柄：${info.name || 'Gamepad'}`);
      }
    },
  }
);

function updateGamepadUI() {
  const el = $('gamepad-status');
  if (!el) return;
  if (state.physicalGamepadCount <= 0) {
    el.textContent = '未检测到';
    return;
  }
  if (state.gamepadAvailable === false) {
    el.textContent = `已连接 ${state.physicalGamepadCount} 个 (需装 ViGEmBus)`;
  } else if (state.gamepadAvailable === true) {
    el.textContent = `已连接 ${state.physicalGamepadCount} 个 (ViGEm 就绪)`;
  } else {
    el.textContent = `已连接 ${state.physicalGamepadCount} 个`;
  }
}

function renderDevices(devices) {
  state.lastDevices = Array.isArray(devices) ? devices : [];
  const metaMap = loadDeviceMeta();
  const groups = new Set();
  for (const d of state.lastDevices) {
    const g = (metaMap[deviceMetaKey(d)]?.group || '').trim();
    if (g) groups.add(g);
  }
  if (state.activeGroup !== 'ALL' && !groups.has(state.activeGroup)) {
    state.activeGroup = 'ALL';
  }

  const tabsEl = $('device-group-tabs');
  if (tabsEl) {
    tabsEl.innerHTML = '';
    if (groups.size > 0) {
      tabsEl.classList.remove('hidden');
      const allGroups = ['ALL', ...Array.from(groups).sort()];
      for (const g of allGroups) {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'group-tab' + (state.activeGroup === g ? ' active' : '');
        btn.textContent = g === 'ALL' ? '全部' : g;
        btn.addEventListener('click', () => {
          state.activeGroup = g;
          renderDevices(state.lastDevices);
        });
        tabsEl.appendChild(btn);
      }
    } else {
      tabsEl.classList.add('hidden');
    }
  }

  const sorted = [...state.lastDevices].sort((a, b) => {
    const ao = a.online !== false ? 1 : 0;
    const bo = b.online !== false ? 1 : 0;
    if (ao !== bo) return bo - ao;
    return String(a.device_name || a.device_id).localeCompare(String(b.device_name || b.device_id));
  });

  const filtered = state.activeGroup === 'ALL'
    ? sorted
    : sorted.filter((d) => (metaMap[deviceMetaKey(d)]?.group || '').trim() === state.activeGroup);

  const grid = $('device-grid');
  const empty = $('device-empty');
  grid.innerHTML = '';
  const onlineCount = state.lastDevices.filter((d) => d.online !== false).length;
  $('device-count').textContent = `${onlineCount} 台在线 / 共 ${state.lastDevices.length} 台`;
  empty.classList.toggle('hidden', filtered.length > 0);

  for (const d of filtered) {
    const isOnline = d.online !== false;
    const metaKey = deviceMetaKey(d);
    const meta = metaMap[metaKey] || {};
    const note = meta.note || d.note || '';
    const group = (meta.group || '').trim();
    const card = document.createElement('div');
    card.className = 'device-card';
    const badgeCls = !isOnline ? '' : d.busy ? 'warn' : 'ok';
    const badgeText = !isOnline ? '离线' : d.busy ? '控制中' : '空闲';
    const title = note ? `${d.device_name || d.device_id} (${note})` : (d.device_name || d.device_id);
    const groupTag = group ? `<span class="device-group-tag">${escapeHtml(group)}</span>` : '';
    const macLine = d.mac_address ? `<span>MAC: ${escapeHtml(d.mac_address)}</span>` : '';
    const actionBtn = isOnline
      ? (d.busy
        ? `<button class="btn danger full">强制接管</button>`
        : `<button class="btn primary full">立即连接</button>`)
      : `<button class="btn secondary full" ${d.mac_address ? '' : 'disabled'}>${d.mac_address ? '⚡ 唤醒 (WOL)' : '未记录 MAC'}</button>`;
    card.innerHTML = `
      <div class="device-card-head">
        <span class="device-name">${escapeHtml(title)}</span>
        <span class="device-card-badges">
          ${groupTag}
          <button class="device-edit-btn" type="button" title="编辑备注/分组">✎</button>
          <span class="badge ${badgeCls}">${badgeText}</span>
        </span>
      </div>
      <div class="device-meta">
        <span>分辨率: ${d.width || '?'} × ${d.height || '?'}</span>
        <span>编码器: ${escapeHtml(d.encoder || 'H.264')}${d.hevc_supported ? ' + HEVC' : ''}</span>
        ${macLine}
      </div>
      ${actionBtn}
    `;
    const editBtn = card.querySelector('.device-edit-btn');
    editBtn.addEventListener('click', () => {
      const nextNote = prompt('设置设备备注（留空清除）：', meta.note || '');
      if (nextNote === null) return;
      const nextGroup = prompt('设置设备分组（如 家里 / 公司，留空清除）：', meta.group || '');
      if (nextGroup === null) return;
      const updated = loadDeviceMeta();
      updated[metaKey] = { note: nextNote.trim(), group: nextGroup.trim() };
      saveDeviceMeta(updated);
      renderDevices(state.lastDevices);
    });
    const btn = card.querySelector('button.full');
    if (isOnline && !d.busy) {
      btn.addEventListener('click', () => connectDevice(d));
    } else if (isOnline && d.busy) {
      btn.addEventListener('click', () => {
        if (confirm('该设备正在被其他客户端控制，确定要强制接管当前会话吗？')) {
          connectDevice(d, { force: true });
        }
      });
    } else if (!isOnline && d.mac_address) {
      btn.addEventListener('click', () => {
        client.sendWOL(d.device_id, d.mac_address);
        toast(`正在发送 WOL 唤醒包至 ${d.mac_address}...`);
      });
    }
    grid.appendChild(card);
  }
}

function updateAudioUI() {
  const hudBtn = $('btn-hud-mute');
  const toggleBtn = $('btn-audio-toggle');
  const muted = state.audioMuted || state.volume === 0;
  hudBtn.textContent = muted ? '🔇' : '🔊';
  hudBtn.title = muted ? '开启声音' : '静音';
  toggleBtn.textContent = state.audioAvailable === false ? '未检测到音频' : (muted ? '开启声音' : '静音');
  $('volume-val').textContent = `${Math.round(state.volume * 100)}%`;
}

function setAudioMuted(muted) {
  state.audioMuted = Boolean(muted);
  const video = $('remote-video');
  video.muted = state.audioMuted || state.volume === 0;
  if (!video.muted && state.view === 'remote') {
    video.play().catch(() => {});
  }
  client.sendAudioEnabled(!video.muted);
  updateAudioUI();
}

function connectDevice(device, opts = {}) {
  state.currentDevice = device;
  state.hevcSupported = Boolean(device.hevc_supported);
  if (!state.hevcSupported && state.codec === 'h265') {
    state.codec = 'h264';
    $('select-codec').value = 'h264';
  }
  const video = $('remote-video');
  video.volume = state.volume;
  video.muted = state.audioMuted;
  $('remote-device-title').textContent = device.device_name || device.device_id;
  $('info-encoder').textContent = device.encoder || '-';
  $('info-res').textContent = `${device.width || '?'}×${device.height || '?'}`;
  $('info-path').textContent = '协商中';
  $('connecting-text').textContent = opts.force
    ? `正在强制接管 ${device.device_name || device.device_id}...`
    : `正在连接 ${device.device_name || device.device_id}...`;
  $('connecting-overlay').classList.remove('hidden');
  $('ctrl-drawer').classList.add('hidden');
  showView('remote');
  client.startSession(device.device_id, { codec: state.codec, force: Boolean(opts.force) });
}

function pushModeConfig() {
  client.sendCtrl({
    type: 'mode',
    mode: state.mode,
    fps: state.fps,
    bitrate_kbps: state.bitrateMbps * 1000,
    auto_bitrate: state.autoBitrate,
  });
}

function pushDisplayConfig() {
  client.sendCtrl({
    type: 'display',
    monitor_index: state.monitorIndex,
    scale_height: state.scaleHeight,
  });
}

function escapeHtml(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
  }[c]));
}

// --- Event wiring ---
$('login-form').addEventListener('submit', (e) => {
  e.preventDefault();
  state.password = $('input-password').value;
  const totp = ($('input-totp')?.value || '').trim();
  $('login-error').textContent = '';
  client.connectWS(state.password, totp);
});

$('btn-logout').addEventListener('click', () => {
  sessionStorage.removeItem('plume_pw');
  client.closeWS();
  showView('login');
});

$('btn-cancel-connect').addEventListener('click', () => {
  client.stopSession(true);
  showView('devices');
});

$('btn-drawer-toggle').addEventListener('click', () => {
  $('ctrl-drawer').classList.toggle('hidden');
});

$('btn-drawer-close').addEventListener('click', () => {
  $('ctrl-drawer').classList.add('hidden');
});

$('btn-disconnect').addEventListener('click', () => {
  client.stopSession(true);
  showView('devices');
});

$('btn-idr').addEventListener('click', () => {
  client.sendCtrl({ type: 'request_idr' });
  toast('已请求关键帧');
});

$('btn-fullscreen').addEventListener('click', async () => {
  try {
    if (!document.fullscreenElement) {
      await document.documentElement.requestFullscreen();
      screen.orientation?.lock?.('landscape').catch(() => {});
    } else {
      await document.exitFullscreen();
    }
  } catch {}
});

document.querySelectorAll('[data-mode]').forEach((btn) => {
  btn.addEventListener('click', () => {
    state.mode = btn.dataset.mode;
    document.querySelectorAll('[data-mode]').forEach((b) => b.classList.toggle('active', b === btn));
    if (state.mode === 'game') {
      state.fps = 60;
      state.bitrateMbps = Math.max(state.bitrateMbps, 10);
    } else {
      state.bitrateMbps = Math.min(state.bitrateMbps, 4);
    }
    $('select-fps').value = String(state.fps);
    $('range-bitrate').value = String(state.bitrateMbps);
    $('bitrate-val').textContent = `${state.bitrateMbps} Mbps`;
    pushModeConfig();
    toast(state.mode === 'game' ? '已切换游戏低延迟模式' : '已切换办公省流模式');
  });
});

$('select-fps').addEventListener('change', (e) => {
  state.fps = Number(e.target.value);
  pushModeConfig();
});

$('select-monitor').addEventListener('change', (e) => {
  state.monitorIndex = Number(e.target.value);
  pushDisplayConfig();
  toast(`正在切换至显示器 ${state.monitorIndex + 1}`);
});

$('select-scale').addEventListener('change', (e) => {
  state.scaleHeight = Number(e.target.value);
  pushDisplayConfig();
  toast(state.scaleHeight === 0 ? '已切换至原生分辨率' : `已切换至 ${state.scaleHeight}p 缩放`);
});

$('select-codec').addEventListener('change', (e) => {
  const next = e.target.value;
  if (next === 'h265') {
    if (!supportsWebRTCH265()) {
      e.target.value = state.codec;
      toast('当前浏览器不支持 WebRTC H.265 解码，继续使用 H.264');
      return;
    }
    if (!state.hevcSupported) {
      e.target.value = state.codec;
      toast('远端电脑未检测到 H.265 编码器，继续使用 H.264');
      return;
    }
  }
  state.codec = next;
  if (state.view === 'remote' && state.currentDevice) {
    $('connecting-text').textContent = `正在切换视频编码 (${next.toUpperCase()})...`;
    $('connecting-overlay').classList.remove('hidden');
    client.startSession(state.currentDevice.device_id, { codec: state.codec });
    toast(`正在切换至 ${next.toUpperCase()} 编码`);
  }
});

$('chk-physical-gamepad').addEventListener('change', (e) => {
  physGamepad.setEnabled(Boolean(e.target.checked));
  toast(e.target.checked ? '已开启物理手柄透传' : '已关闭物理手柄透传');
});

$('chk-abr').addEventListener('change', (e) => {
  state.autoBitrate = Boolean(e.target.checked);
  pushModeConfig();
  toast(state.autoBitrate ? '已开启弱网自适应码率' : '已关闭弱网自适应码率');
});

$('chk-privacy').addEventListener('change', (e) => {
  const on = Boolean(e.target.checked);
  client.sendCtrl({ type: 'privacy', privacy_enabled: on });
  toast(on ? '正在开启隐私屏...' : '正在关闭隐私屏...');
});

$('btn-match-res').addEventListener('click', () => {
  const dpr = window.devicePixelRatio || 1;
  const w = Math.round(window.innerWidth * dpr);
  const h = Math.round(window.innerHeight * dpr);
  client.sendCtrl({ type: 'match_res', width: w, height: h });
  toast(`已请求匹配分辨率 ${w}×${h}`);
});

$('btn-restore-res').addEventListener('click', () => {
  client.sendCtrl({ type: 'match_res', restore: true });
  toast('已请求恢复远端原始分辨率');
});

document.querySelectorAll('[data-power]').forEach((btn) => {
  btn.addEventListener('click', () => {
    const action = btn.dataset.power;
    const labels = {
      lock: '锁屏',
      sleep: '睡眠',
      restart: '重启远端电脑',
      shutdown: '关闭远端电脑',
    };
    const label = labels[action] || action;
    if (!confirm(`确定要执行「${label}」吗？`)) return;
    client.sendCtrl({ type: 'power', action });
    toast(`已发送电源指令：${label}`);
  });
});

$('range-bitrate').addEventListener('input', (e) => {
  state.bitrateMbps = Number(e.target.value);
  $('bitrate-val').textContent = `${state.bitrateMbps} Mbps`;
});

$('range-bitrate').addEventListener('change', () => {
  pushModeConfig();
});

document.querySelectorAll('[data-touch]').forEach((btn) => {
  btn.addEventListener('click', () => {
    state.touchMode = btn.dataset.touch;
    document.querySelectorAll('[data-touch]').forEach((b) => b.classList.toggle('active', b === btn));
    touchCtrl.setMode(state.touchMode);
  });
});

$('btn-pointer-lock').addEventListener('click', () => {
  $('ctrl-drawer').classList.add('hidden');
  pcCtrl.togglePointerLock();
});

$('btn-gamepad-toggle').addEventListener('click', () => {
  state.gamepadOn = !state.gamepadOn;
  gamepadMgr.setVisible(state.gamepadOn);
  $('btn-gamepad-toggle').textContent = state.gamepadOn ? '隐藏手柄' : '虚拟手柄';
});

$('btn-gamepad-edit').addEventListener('click', () => {
  state.gamepadOn = true;
  gamepadMgr.setVisible(true);
  gamepadMgr.setEditing(true);
  $('btn-gamepad-toggle').textContent = '隐藏手柄';
  $('ctrl-drawer').classList.add('hidden');
});

document.querySelectorAll('[data-combo]').forEach((btn) => {
  btn.addEventListener('click', () => {
    const keys = btn.dataset.combo.split('+');
    keys.forEach((k) => client.sendKey(k, true));
    setTimeout(() => {
      [...keys].reverse().forEach((k) => client.sendKey(k, false));
    }, 50);
  });
});

$('btn-send-text').addEventListener('click', () => {
  const input = $('input-soft-text');
  if (!input.value) return;
  client.sendCtrl({ type: 'type_text', text: input.value });
  input.value = '';
  toast('已发送文字');
});

$('chk-auto-clip').addEventListener('change', (e) => {
  state.autoClip = Boolean(e.target.checked);
  toast(state.autoClip ? '已开启剪贴板自动同步' : '已关闭剪贴板自动同步');
});

window.addEventListener('focus', () => {
  tryAutoPushClipboard();
});

document.addEventListener('click', async () => {
  if (!state.pendingClipText) return;
  const text = state.pendingClipText;
  try {
    await navigator.clipboard.writeText(text);
    state.pendingClipText = '';
    toast('已自动同步远端剪贴板');
  } catch {}
});

$('btn-clip-push').addEventListener('click', async () => {
  try {
    const text = await navigator.clipboard.readText();
    state.lastClipText = text;
    client.sendCtrl({ type: 'clipboard_set', text });
    toast('已发送到电脑剪贴板');
  } catch {
    const text = prompt('请输入要发送到电脑剪贴板的文本：');
    if (text !== null) {
      state.lastClipText = text;
      client.sendCtrl({ type: 'clipboard_set', text });
    }
  }
});

// File transfer browser & drag-and-drop
function renderFileBrowser(msg) {
  state.fileParentDir = msg.parent || '';
  $('file-cur-path').value = msg.path || '';
  const scWrap = $('file-shortcuts');
  scWrap.innerHTML = '';
  for (const sc of (msg.shortcuts || [])) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'file-shortcut-btn';
    btn.textContent = sc.name;
    btn.addEventListener('click', () => fileClient.listDir(sc.path));
    scWrap.appendChild(btn);
  }
  const listWrap = $('file-list');
  listWrap.innerHTML = '';
  if (!msg.ok) {
    const err = document.createElement('div');
    err.className = 'muted';
    err.textContent = msg.error || '读取目录失败';
    listWrap.appendChild(err);
    return;
  }
  for (const entry of (msg.entries || [])) {
    const row = document.createElement('div');
    row.className = 'file-row';
    row.innerHTML = `
      <span class="file-row-name">${entry.is_dir ? '📁' : '📄'} ${escapeHtml(entry.name)}</span>
      <span class="file-row-meta">${entry.is_dir ? '' : formatBytes(entry.size)}</span>
    `;
    row.addEventListener('click', () => {
      if (entry.is_dir) {
        fileClient.listDir(entry.path);
      } else {
        fileClient.downloadFile(entry.path);
        toast(`开始下载：${entry.name}`);
      }
    });
    listWrap.appendChild(row);
  }
}

function renderFileTasks(tasks) {
  const wrap = $('file-tasks');
  wrap.innerHTML = '';
  for (const t of tasks.slice(-5).reverse()) {
    const pct = t.total > 0 ? Math.min(100, Math.round((t.done / t.total) * 100)) : (t.status === 'done' ? 100 : 0);
    const el = document.createElement('div');
    el.className = 'file-task';
    el.innerHTML = `
      <div class="file-task-head">
        <span class="file-task-name">${t.dir === 'up' ? '↑' : '↓'} ${escapeHtml(t.name)}</span>
        <span class="muted">${t.status === 'active' ? `${pct}% ${t.speedMBs.toFixed(1)}MB/s` : (t.status === 'done' ? '完成' : '失败')}</span>
      </div>
      <div class="file-progress ${t.status === 'done' ? 'done' : t.status === 'error' ? 'error' : ''}">
        <div style="width:${pct}%"></div>
      </div>
    `;
    wrap.appendChild(el);
  }
}

$('btn-file-toggle').addEventListener('click', () => {
  const box = $('file-browser');
  box.classList.toggle('hidden');
  if (!box.classList.contains('hidden')) {
    fileClient.listDir(fileClient.currentDir || '');
  }
});

$('btn-file-up').addEventListener('click', () => {
  if (state.fileParentDir) fileClient.listDir(state.fileParentDir);
});

$('btn-file-refresh').addEventListener('click', () => {
  fileClient.listDir(fileClient.currentDir || '');
});

$('input-upload-files').addEventListener('change', (e) => {
  if (e.target.files?.length) {
    fileClient.uploadFiles(e.target.files);
    e.target.value = '';
  }
});

const videoStage = $('video-stage');
let dragDepth = 0;
videoStage.addEventListener('dragenter', (e) => {
  if (state.view !== 'remote') return;
  if (!e.dataTransfer?.types?.includes('Files')) return;
  e.preventDefault();
  dragDepth++;
  $('drop-overlay').classList.remove('hidden');
});
videoStage.addEventListener('dragover', (e) => {
  if (state.view !== 'remote') return;
  if (!e.dataTransfer?.types?.includes('Files')) return;
  e.preventDefault();
});
videoStage.addEventListener('dragleave', () => {
  dragDepth = Math.max(0, dragDepth - 1);
  if (dragDepth === 0) $('drop-overlay').classList.add('hidden');
});
videoStage.addEventListener('drop', (e) => {
  dragDepth = 0;
  $('drop-overlay').classList.add('hidden');
  if (state.view !== 'remote') return;
  if (e.dataTransfer?.files?.length) {
    e.preventDefault();
    fileClient.uploadFiles(e.dataTransfer.files);
    toast(`正在上传 ${e.dataTransfer.files.length} 个文件...`);
  }
});

$('btn-clip-pull').addEventListener('click', () => {
  client.sendCtrl({ type: 'clipboard_get' });
});

$('btn-hud-mute').addEventListener('click', () => {
  setAudioMuted(!state.audioMuted);
});

$('btn-audio-toggle').addEventListener('click', () => {
  setAudioMuted(!state.audioMuted);
});

$('range-volume').addEventListener('input', (e) => {
  state.volume = Number(e.target.value) / 100;
  const video = $('remote-video');
  video.volume = state.volume;
  if (state.volume === 0) {
    video.muted = true;
  } else if (!state.audioMuted) {
    video.muted = false;
  }
  updateAudioUI();
});

$('range-volume').addEventListener('change', () => {
  const video = $('remote-video');
  client.sendAudioEnabled(!video.muted);
});

updateAudioUI();

// Register lightweight PWA Service Worker
if ('serviceWorker' in navigator) {
  navigator.serviceWorker.register('/sw.js').catch(() => {});
}

// Portrait orientation tip listeners
$('btn-rotate-dismiss')?.addEventListener('click', () => {
  state.rotateDismissed = true;
  updateOrientationTip();
});
window.addEventListener('resize', updateOrientationTip);
window.addEventListener('orientationchange', updateOrientationTip);

// Probe server security settings (e.g. TOTP requirement) before optional auto-login
(async () => {
  try {
    const resp = await fetch('/api/server-info');
    if (resp.ok) {
      const info = await resp.json();
      if (info.totp_required) {
        state.totpRequired = true;
        $('totp-row')?.classList.remove('hidden');
      }
    }
  } catch {}
  const savedPw = sessionStorage.getItem('plume_pw');
  if (savedPw && !state.totpRequired) {
    state.password = savedPw;
    $('input-password').value = savedPw;
    client.connectWS(savedPw);
  }
})();
