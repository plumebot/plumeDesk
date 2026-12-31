<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount, nextTick } from 'vue';
import { Volume2, VolumeX, FolderOpen, Keyboard, Power, Maximize2, X, Gamepad2 } from 'lucide-vue-next';
import { state, persistPrefs, toast, type DeviceInfo } from '@/stores/app';
import { PlumeClient, supportsWebRTCH265 } from '@/core/rtc.js';
import { PCInputController } from '@/core/input_pc.js';
import { TouchInputController } from '@/core/input_touch.js';
import { PhysicalGamepadController } from '@/core/input_gamepad.js';
import { FileTransferClient, formatBytes } from '@/core/file_transfer.js';
import { VirtualGamepadManager } from '@/core/keymap_editor.js';
import { setGlobalHotkeyHook, setRemoteMobileMode } from '@/bridge/native';

const props = defineProps<{
  client: InstanceType<typeof PlumeClient>;
  device: DeviceInfo;
  force: boolean;
}>();

const emit = defineEmits<{
  (e: 'exit'): void;
}>();

const videoEl = ref<HTMLVideoElement | null>(null);
const cursorEl = ref<HTMLElement | null>(null);
const padOverlayEl = ref<HTMLElement | null>(null);

const connecting = ref(true);
const connectingText = ref('正在建立低延迟 WebRTC 连接...');
const toolbarOpen = ref(false);
const drawerOpen = ref(false);
const filePanelOpen = ref(false);
const dropActive = ref(false);

const rtt = ref(0);
const fps = ref(0);
const mbps = ref(0);
const lossPct = ref(0);
const pathType = ref('...');
const health = ref<'good' | 'warn' | 'bad'>('good');
const encoder = ref('-');
const resText = ref('-');
const actualKbps = ref(0);

const audioMuted = ref(false);
const volume = ref(0.85);
const audioAvailable = ref(false);
const privacyEnabled = ref(false);
const virtualDisplay = ref(false);
const pointerLocked = ref(false);
const monitors = ref<Array<{ index: number; name: string; width: number; height: number; is_primary: boolean }>>([]);
const monitorIndex = ref(0);
const scaleHeight = ref(state.prefs.scaleHeight);
const codec = ref(state.prefs.codec);
const hevcSupported = ref(Boolean(props.device.hevc_supported));

const softText = ref('');
const gamepadOn = ref(false);
const padEditing = ref(false);
const physPadCount = ref(0);
const physPadAvail = ref<boolean | null>(null);

// File transfer state
const fileReady = ref(false);
const fileCurPath = ref('');
const fileParentPath = ref('');
const fileShortcuts = ref<Array<{ name: string; path: string }>>([]);
const fileEntries = ref<Array<{ name: string; path: string; is_dir: boolean; size: number }>>([]);
const fileTasks = ref<Array<{ id: string; dir: string; name: string; done: number; total: number; speedMBs: number; status: string; error?: string }>>([]);

// Mobile float ball
const ballOpen = ref(false);
const isTouch = 'ontouchstart' in window || navigator.maxTouchPoints > 0;

let pcInput: InstanceType<typeof PCInputController> | null = null;
let touchCtrl: InstanceType<typeof TouchInputController> | null = null;
let physGamepad: InstanceType<typeof PhysicalGamepadController> | null = null;
let padManager: InstanceType<typeof VirtualGamepadManager> | null = null;
let fileClient: InstanceType<typeof FileTransferClient> | null = null;
let lastClipText = '';
let pendingClipText = '';
let onTrackFn: ((s: MediaStream) => void) | null = null;

function isSessionActive() {
  return state.view === 'remote' && !drawerOpen.value && !filePanelOpen.value;
}

function sendModeUpdate() {
  props.client.sendCtrl({
    type: 'mode',
    mode: state.prefs.mode,
    fps: Number(state.prefs.fps),
    bitrate_kbps: Number(state.prefs.bitrateMbps) * 1000,
    auto_bitrate: Boolean(state.prefs.autoBitrate),
  });
  persistPrefs();
}

function setMode(m: 'office' | 'game') {
  state.prefs.mode = m;
  if (m === 'game' && state.prefs.bitrateMbps < 8) {
    state.prefs.bitrateMbps = 10;
  }
  sendModeUpdate();
  toast(m === 'game' ? '已切换：游戏低延迟' : '已切换：办公省流');
}

function changeDisplay() {
  state.prefs.scaleHeight = scaleHeight.value;
  persistPrefs();
  props.client.sendCtrl({
    type: 'display',
    monitor_index: Number(monitorIndex.value),
    scale_height: Number(scaleHeight.value),
  });
}

function changeCodec() {
  state.prefs.codec = codec.value;
  persistPrefs();
  props.client.startSession(props.device.device_id, {
    codec: codec.value === 'h265' && supportsWebRTCH265() ? 'h265' : 'h264',
  });
  connecting.value = true;
  connectingText.value = `正在协商 ${codec.value.toUpperCase()} 编码...`;
}

function toggleAudioMute() {
  audioMuted.value = !audioMuted.value;
  if (videoEl.value) videoEl.value.muted = audioMuted.value;
  props.client.sendAudioEnabled(!audioMuted.value);
}

function changeVolume() {
  if (videoEl.value) {
    videoEl.value.volume = volume.value;
    if (volume.value > 0 && audioMuted.value) {
      audioMuted.value = false;
      videoEl.value.muted = false;
      props.client.sendAudioEnabled(true);
    }
  }
}

function togglePrivacy() {
  privacyEnabled.value = !privacyEnabled.value;
  props.client.sendCtrl({ type: 'privacy', privacy_enabled: privacyEnabled.value });
}

function matchRes(restore: boolean) {
  if (restore) {
    props.client.sendCtrl({ type: 'match_res', restore: true });
    toast('已请求恢复远端原始分辨率');
    return;
  }
  props.client.sendCtrl({
    type: 'match_res',
    width: Math.round(window.screen.width * (window.devicePixelRatio || 1)),
    height: Math.round(window.screen.height * (window.devicePixelRatio || 1)),
  });
  toast('已请求匹配当前屏幕比例');
}

function togglePointerLock() {
  pcInput?.togglePointerLock();
}

async function toggleGlobalHotkeys() {
  state.prefs.globalHotkeys = !state.prefs.globalHotkeys;
  persistPrefs();
  const ok = await setGlobalHotkeyHook(state.prefs.globalHotkeys);
  toast(state.prefs.globalHotkeys ? (ok ? '已启用全局系统快捷键透传' : '当前环境不支持低级键盘钩子') : '已关闭全局快捷键透传');
}

function setTouchMode(m: 'trackpad' | 'direct') {
  state.prefs.touchMode = m;
  persistPrefs();
  touchCtrl?.setMode(m);
}

function toggleVirtualPad() {
  gamepadOn.value = !gamepadOn.value;
  padManager?.setVisible(gamepadOn.value);
  if (!gamepadOn.value) padEditing.value = false;
}

function togglePadEdit() {
  if (!gamepadOn.value) {
    gamepadOn.value = true;
    padManager?.setVisible(true);
  }
  padEditing.value = !padEditing.value;
  padManager?.setEditing(padEditing.value);
}

function sendCombo(combo: string) {
  const keys = combo.split('+');
  keys.forEach((k) => props.client.sendKey(k, true));
  setTimeout(() => [...keys].reverse().forEach((k) => props.client.sendKey(k, false)), 50);
  toast(`已发送 ${combo}`);
}

function sendText() {
  if (!softText.value) return;
  props.client.sendCtrl({ type: 'type_text', text: softText.value });
  softText.value = '';
}

async function pullClipboard() {
  props.client.sendCtrl({ type: 'clipboard_get' });
}

async function pushClipboard() {
  try {
    const t = await navigator.clipboard.readText();
    if (t) {
      lastClipText = t;
      props.client.sendCtrl({ type: 'clipboard_set', text: t });
      toast('已发送剪贴板到电脑');
    }
  } catch {
    const fallback = prompt('浏览器限制读取剪贴板，请粘贴文本：');
    if (fallback) props.client.sendCtrl({ type: 'clipboard_set', text: fallback });
  }
}

function powerAction(action: 'lock' | 'sleep' | 'restart' | 'shutdown') {
  const label = { lock: '锁屏', sleep: '睡眠', restart: '重启', shutdown: '关机' }[action];
  if (!confirm(`确定对远端电脑执行「${label}」操作吗？`)) return;
  props.client.sendCtrl({ type: 'power', action });
  toast(`已发送${label}指令`);
}

function toggleFullscreen() {
  if (document.fullscreenElement) {
    document.exitFullscreen().catch(() => {});
  } else {
    document.documentElement.requestFullscreen?.().catch(() => {});
  }
}

function onUploadFiles(ev: Event) {
  const input = ev.target as HTMLInputElement;
  if (input.files && input.files.length > 0) {
    void fileClient?.uploadFiles(input.files, fileCurPath.value);
    input.value = '';
  }
}

function onDropFile(ev: DragEvent) {
  ev.preventDefault();
  dropActive.value = false;
  if (ev.dataTransfer?.files?.length) {
    filePanelOpen.value = true;
    void fileClient?.uploadFiles(ev.dataTransfer.files, fileCurPath.value);
  }
}

function openFileDir(path: string) {
  fileClient?.listDir(path);
}

function disconnect() {
  props.client.stopSession(true);
  emit('exit');
}

function handlePointerLockChange() {
  pointerLocked.value = document.pointerLockElement === videoEl.value;
}

onMounted(async () => {
  await nextTick();
  setRemoteMobileMode(true);
  if (state.platform === 'pc' && state.prefs.globalHotkeys) {
    void setGlobalHotkeyHook(true);
  }

  // Android hardware back exits remote cleanly.
  window.__plumeOnBackPressed = () => {
    if (filePanelOpen.value) { filePanelOpen.value = false; return true; }
    if (drawerOpen.value) { drawerOpen.value = false; return true; }
    disconnect();
    return true;
  };

  fileClient = new FileTransferClient({
    onReady(ready: boolean) { fileReady.value = ready; },
    onList(msg: Record<string, unknown>) {
      if (msg.ok) {
        fileCurPath.value = String(msg.path || '');
        fileParentPath.value = String(msg.parent || '');
        fileShortcuts.value = (msg.shortcuts as Array<{ name: string; path: string }>) || [];
        fileEntries.value = (msg.entries as Array<{ name: string; path: string; is_dir: boolean; size: number }>) || [];
      } else if (msg.error) {
        toast(String(msg.error));
      }
    },
    onTasks(list: Array<{ id: string; dir: string; name: string; done: number; total: number; speedMBs: number; status: string; error?: string }>) {
      fileTasks.value = list;
    },
    onToast(m: string) { toast(m); },
  });

  if (videoEl.value) {
    pcInput = new PCInputController(videoEl.value, props.client, isSessionActive, {
      onBeforePaste: () => {
        if (!state.prefs.autoClip) return;
        navigator.clipboard?.readText?.().then((t) => {
          if (t && t !== lastClipText) {
            lastClipText = t;
            props.client.sendCtrl({ type: 'clipboard_set', text: t });
          }
        }).catch(() => {});
      },
    });
  }
  if (videoEl.value && cursorEl.value) {
    touchCtrl = new TouchInputController(videoEl.value, cursorEl.value, props.client, isSessionActive);
    if (isTouch) touchCtrl.setMode(state.prefs.touchMode);
    void touchCtrl.requestWakeLock();
  }
  physGamepad = new PhysicalGamepadController(props.client, isSessionActive, {
    onStateChange(info: { count: number }) {
      physPadCount.value = info.count;
    },
  });
  physGamepad.setEnabled(state.prefs.physicalGamepad);

  if (padOverlayEl.value) {
    try {
      padManager = new VirtualGamepadManager(padOverlayEl.value, props.client, {
        onToast: (m: string) => toast(m),
      });
    } catch {}
  }

  onTrackFn = (stream: MediaStream) => {
    if (!videoEl.value) return;
    if (videoEl.value.srcObject !== stream) videoEl.value.srcObject = stream;
    videoEl.value.volume = volume.value;
    videoEl.value.muted = audioMuted.value;
    videoEl.value.play().catch(() => {
      if (!videoEl.value) return;
      videoEl.value.muted = true;
      audioMuted.value = true;
      videoEl.value.play().catch(() => {});
      toast('浏览器限制自动播放声音，点击顶部声音图标开启');
    });
    connecting.value = false;
  };

  // Wire per-session callbacks onto client.
  props.client.h.onTrack = onTrackFn;
  props.client.h.onRTCState = (st: string) => {
    if (st === 'connecting') connectingText.value = '正在打洞直连 / 协商传输通道...';
    else if (st === 'connected') connecting.value = false;
    else if (st === 'disconnected') toast('网络波动，正在尝试恢复...');
  };
  props.client.h.onStats = (s: { rtt: number; fps: number; mbps: number; pathType: string; width: number; height: number; lossPct: number; health: 'good' | 'warn' | 'bad' }) => {
    rtt.value = s.rtt;
    fps.value = s.fps;
    mbps.value = Number(s.mbps.toFixed(1));
    lossPct.value = Number(s.lossPct.toFixed(1));
    if (s.pathType) pathType.value = s.pathType;
    health.value = s.health;
    if (s.width && s.height) resText.value = `${s.width}×${s.height}`;
  };
  props.client.h.onHostInfo = (info: Record<string, unknown>) => {
    if (info.encoder) encoder.value = String(info.encoder);
    if (typeof info.hevcSupported === 'boolean') hevcSupported.value = info.hevcSupported;
    if (typeof info.actualKbps === 'number') actualKbps.value = info.actualKbps;
    if (typeof info.audioAvailable === 'boolean') audioAvailable.value = info.audioAvailable;
    if (typeof info.privacyEnabled === 'boolean') privacyEnabled.value = info.privacyEnabled;
    if (typeof info.virtualDisplay === 'boolean') virtualDisplay.value = info.virtualDisplay;
    if (typeof info.gamepadAvailable === 'boolean') physPadAvail.value = info.gamepadAvailable;
    if (Array.isArray(info.monitors)) {
      monitors.value = info.monitors as typeof monitors.value;
    }
  };
  props.client.h.onCursor = (shape: string) => {
    if (videoEl.value) videoEl.value.style.cursor = shape;
    touchCtrl?.setCursorShape(shape);
  };
  props.client.h.onClipboardData = async (text: string, auto: boolean) => {
    if (!text) return;
    if (auto && !state.prefs.autoClip) return;
    lastClipText = text;
    try {
      await navigator.clipboard.writeText(text);
      if (!auto) toast('已同步远端剪贴板');
    } catch {
      pendingClipText = text;
      if (!auto) toast('剪贴板权限受限，点击页面后重试');
    }
  };
  props.client.h.onFileChannel = (ch: RTCDataChannel | null) => {
    if (ch) fileClient?.attachChannel(ch);
    else fileClient?.detachChannel();
  };
  props.client.h.onCodecFallback = () => {
    codec.value = 'h264';
    toast('当前浏览器不支持 WebRTC H.265，已自动回退 H.264');
  };

  document.addEventListener('pointerlockchange', handlePointerLockChange);

  const reqCodec = codec.value === 'h265' && hevcSupported.value && supportsWebRTCH265() ? 'h265' : 'h264';
  props.client.startSession(props.device.device_id, { codec: reqCodec, force: props.force });
});

onBeforeUnmount(() => {
  document.removeEventListener('pointerlockchange', handlePointerLockChange);
  window.__plumeOnBackPressed = undefined;
  void setGlobalHotkeyHook(false);
  setRemoteMobileMode(false);
  touchCtrl?.releaseWakeLock();
  physGamepad?.destroy();
  fileClient?.detachChannel();
  props.client.h.onTrack = undefined;
  props.client.h.onFileChannel = undefined;
  if (document.pointerLockElement) {
    document.exitPointerLock();
  }
  if (pendingClipText) pendingClipText = '';
});
</script>

<template>
  <div
    class="remote-root"
    @dragover.prevent="dropActive = true"
    @dragleave.self="dropActive = false"
    @drop="onDropFile"
  >
    <video ref="videoEl" class="remote-video" autoplay playsinline :muted="audioMuted"></video>
    <div ref="cursorEl" class="virtual-cursor hidden"></div>
    <div ref="padOverlayEl" class="gamepad-overlay" :class="{ hidden: !gamepadOn, editing: padEditing }"></div>

    <div v-if="dropActive" class="drop-overlay">
      <div class="drop-box mono">DROP // 松手上传文件至远端电脑</div>
    </div>

    <div v-if="connecting" class="connecting-overlay">
      <div class="mono" style="font-size:13px;letter-spacing:0.14em;">{{ connectingText }}</div>
      <button class="btn ghost sm" type="button" @click="disconnect">返回设备列表</button>
    </div>

    <!-- Desktop Top Collapsible Toolbar -->
    <div v-if="!isTouch" class="uu-top-anchor">
      <button class="uu-handle mono" type="button" @click="toolbarOpen = !toolbarOpen">
        <span class="st-dot online" style="background:#f4f4f5;"></span>
        <span>{{ device.note || device.device_name }}</span>
        <span>{{ toolbarOpen ? '▲' : '▼' }}</span>
      </button>
      <div v-if="toolbarOpen" class="uu-toolbar">
        <button class="tb-tool" :class="{ active: state.prefs.mode === 'game' }" @click="setMode('game')">游戏</button>
        <button class="tb-tool" :class="{ active: state.prefs.mode === 'office' }" @click="setMode('office')">办公</button>
        <span class="tb-sep"></span>
        <button class="tb-tool" :class="{ active: privacyEnabled }" @click="togglePrivacy">隐私屏</button>
        <button class="tb-tool" :class="{ active: pointerLocked }" @click="togglePointerLock">锁视角</button>
        <button class="tb-tool" v-if="state.platform === 'pc'" :class="{ active: state.prefs.globalHotkeys }" @click="toggleGlobalHotkeys">热键透传</button>
        <span class="tb-sep"></span>
        <button class="tb-tool" @click="filePanelOpen = !filePanelOpen"><FolderOpen :size="13" /> 文件</button>
        <button class="tb-tool" @click="toggleAudioMute">
          <VolumeX v-if="audioMuted" :size="13" />
          <Volume2 v-else :size="13" />
        </button>
        <button class="tb-tool" @click="sendCombo('ControlLeft+AltLeft+Delete')"><Keyboard :size="13" /> CAD</button>
        <button class="tb-tool" @click="drawerOpen = true">更多设置</button>
        <button class="tb-tool" @click="toggleFullscreen"><Maximize2 :size="13" /></button>
        <span class="tb-sep"></span>
        <button class="tb-tool" style="border-color:rgba(255,255,255,0.3);color:#fff;" @click="disconnect">断开</button>
      </div>
    </div>

    <!-- Mobile Float Ball -->
    <template v-else>
      <button class="float-ball mono" type="button" @click="ballOpen = !ballOpen">
        {{ ballOpen ? '×' : 'MENU' }}
      </button>
      <div v-if="ballOpen" class="float-menu">
        <button class="fm-item" :class="{ active: state.prefs.touchMode === 'trackpad' }" @click="setTouchMode('trackpad')">触控板</button>
        <button class="fm-item" :class="{ active: state.prefs.touchMode === 'direct' }" @click="setTouchMode('direct')">直触</button>
        <button class="fm-item" :class="{ active: gamepadOn }" @click="toggleVirtualPad">虚拟手柄</button>
        <button class="fm-item" :class="{ active: padEditing }" @click="togglePadEdit">编辑键位</button>
        <button class="fm-item" @click="filePanelOpen = true; ballOpen = false">文件</button>
        <button class="fm-item" @click="drawerOpen = true; ballOpen = false">设置</button>
        <button class="fm-item" @click="toggleAudioMute">{{ audioMuted ? '开声音' : '静音' }}</button>
        <button class="fm-item" @click="pullClipboard">同步剪贴</button>
        <button class="fm-item" style="border-color:#fff;" @click="disconnect">断开</button>
      </div>
    </template>

    <!-- Perf HUD -->
    <div class="perf-hud mono" @click="drawerOpen = !drawerOpen">
      <span>{{ pathType }}</span>
      <span>{{ rtt }}MS</span>
      <span>{{ fps }}FPS</span>
      <span>{{ mbps }}M</span>
      <span>{{ lossPct }}%</span>
    </div>

    <!-- File Transfer Drawer -->
    <aside v-if="filePanelOpen" class="side-drawer mech-box">
      <div class="drawer-head">
        <b class="mono">FILES // {{ fileReady ? 'READY' : 'WAIT' }}</b>
        <button class="icon-btn" @click="filePanelOpen = false"><X :size="15" /></button>
      </div>
      <div style="display:flex;gap:6px;margin-bottom:8px;">
        <label class="btn primary sm" style="flex:1;cursor:pointer;">
          上传文件
          <input type="file" multiple hidden @change="onUploadFiles" />
        </label>
        <button class="btn secondary sm" @click="openFileDir(fileParentPath)">上一级</button>
        <button class="btn secondary sm" @click="openFileDir(fileCurPath)">刷新</button>
      </div>
      <div class="chip-group" style="margin-bottom:8px;">
        <button v-for="sc in fileShortcuts" :key="sc.path" class="chip mono" style="padding:3px 7px;font-size:10.5px;" @click="openFileDir(sc.path)">
          {{ sc.name }}
        </button>
      </div>
      <input :value="fileCurPath" readonly class="input mono" style="margin-bottom:8px;font-size:11px;" />
      <div class="file-list">
        <div
          v-for="item in fileEntries"
          :key="item.path"
          class="file-row"
          @click="item.is_dir ? openFileDir(item.path) : undefined"
        >
          <span class="file-name">{{ item.is_dir ? '[DIR] ' : '' }}{{ item.name }}</span>
          <button v-if="!item.is_dir" class="btn ghost sm" style="padding:2px 6px;" @click.stop="fileClient?.downloadFile(item.path)">
            {{ formatBytes(item.size) }} ↓
          </button>
        </div>
      </div>
      <div v-if="fileTasks.length > 0" class="task-list">
        <div v-for="t in fileTasks" :key="t.id" class="task-item mono">
          <div style="display:flex;justify-content:space-between;font-size:10.5px;">
            <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">{{ t.dir === 'up' ? '↑' : '↓' }} {{ t.name }}</span>
            <span>{{ t.status === 'done' ? 'OK' : t.status === 'error' ? 'ERR' : `${Math.round((t.done / Math.max(1, t.total)) * 100)}%` }}</span>
          </div>
        </div>
      </div>
    </aside>

    <!-- Full Control Drawer -->
    <aside v-if="drawerOpen" class="side-drawer mech-box">
      <div class="drawer-head">
        <b class="mono">CONTROL // PANEL</b>
        <button class="icon-btn" @click="drawerOpen = false"><X :size="15" /></button>
      </div>
      <div class="drawer-scroll">
        <div class="info-kv mono">
          <span>编码器</span><span>{{ encoder }}</span>
          <span>分辨率</span><span>{{ resText }}</span>
          <span>实际码率</span><span>{{ actualKbps ? `${actualKbps} kbps` : '-' }}</span>
        </div>

        <div class="d-sec">
          <div class="d-lbl mono">STREAM</div>
          <div class="chip-group" style="margin-bottom:8px;">
            <button class="chip" :class="{ active: state.prefs.mode === 'office' }" @click="setMode('office')">办公省流</button>
            <button class="chip" :class="{ active: state.prefs.mode === 'game' }" @click="setMode('game')">游戏低延迟</button>
          </div>
          <div class="field"><label>帧率</label>
            <select v-model.number="state.prefs.fps" class="select" @change="sendModeUpdate">
              <option :value="30">30 FPS</option><option :value="60">60 FPS</option>
            </select>
          </div>
          <div class="field"><label>编码</label>
            <select v-model="codec" class="select" @change="changeCodec">
              <option value="h264">H.264</option><option value="h265">H.265 / HEVC</option>
            </select>
          </div>
          <div v-if="monitors.length > 0" class="field"><label>显示器</label>
            <select v-model.number="monitorIndex" class="select" @change="changeDisplay">
              <option v-for="m in monitors" :key="m.index" :value="m.index">
                {{ m.is_primary ? '主屏' : `副屏 ${m.index}` }} · {{ m.width }}×{{ m.height }}
              </option>
            </select>
          </div>
          <div class="field"><label>缩放输出</label>
            <select v-model.number="scaleHeight" class="select" @change="changeDisplay">
              <option :value="0">原生分辨率</option><option :value="1080">1080p</option><option :value="720">720p</option>
            </select>
          </div>
          <div class="field"><label>码率上限 ({{ state.prefs.bitrateMbps }} Mbps)</label>
            <input v-model.number="state.prefs.bitrateMbps" type="range" min="1" max="25" @change="sendModeUpdate" />
          </div>
          <div class="setting-row"><span>弱网自适应 (ABR)</span><label class="switch"><input v-model="state.prefs.autoBitrate" type="checkbox" @change="sendModeUpdate" /><span class="slider"></span></label></div>
          <div class="setting-row"><span>隐私屏</span><label class="switch"><input :checked="privacyEnabled" type="checkbox" @change="togglePrivacy" /><span class="slider"></span></label></div>
          <div style="display:flex;gap:6px;margin-top:6px;">
            <button class="btn secondary sm full" @click="matchRes(false)">匹配比例</button>
            <button class="btn secondary sm full" @click="matchRes(true)">恢复原分辨率</button>
          </div>
          <div v-if="virtualDisplay" class="mono" style="font-size:10px;color:var(--ink-3);margin-top:4px;">VDD 虚拟显示器已检测到</div>
        </div>

        <div class="d-sec">
          <div class="d-lbl mono">INPUT &amp; AUDIO</div>
          <div class="setting-row">
            <span><Gamepad2 :size="12" style="vertical-align:middle;" /> 物理手柄透传 ({{ physPadCount }})</span>
            <label class="switch"><input v-model="state.prefs.physicalGamepad" type="checkbox" @change="physGamepad?.setEnabled(state.prefs.physicalGamepad); persistPrefs()" /><span class="slider"></span></label>
          </div>
          <div class="field"><label>音量 ({{ Math.round(volume * 100) }}%)</label>
            <input v-model.number="volume" type="range" min="0" max="1" step="0.05" @input="changeVolume" />
          </div>
          <div class="setting-row"><span>自动双向剪贴板</span><label class="switch"><input v-model="state.prefs.autoClip" type="checkbox" @change="persistPrefs" /><span class="slider"></span></label></div>
          <div style="display:flex;gap:6px;margin-top:6px;">
            <button class="btn secondary sm full" @click="pushClipboard">发送到电脑</button>
            <button class="btn secondary sm full" @click="pullClipboard">从电脑读取</button>
          </div>
        </div>

        <div class="d-sec">
          <div class="d-lbl mono">SHORTCUTS &amp; TEXT</div>
          <div class="chip-group" style="margin-bottom:8px;">
            <button v-for="c in ['Escape','Tab','MetaLeft+KeyD','AltLeft+Tab','ControlLeft+KeyC','ControlLeft+KeyV','ControlLeft+AltLeft+Delete']" :key="c" class="chip mono" style="font-size:10px;padding:3px 7px;" @click="sendCombo(c)">
              {{ c.replace(/Left/g,'').replace(/Key/g,'') }}
            </button>
          </div>
          <div style="display:flex;gap:6px;">
            <input v-model="softText" class="input" placeholder="输入文字发送到远端..." @keyup.enter="sendText" />
            <button class="btn secondary sm" @click="sendText">发送</button>
          </div>
        </div>

        <div class="d-sec">
          <div class="d-lbl mono">POWER</div>
          <div style="display:grid;grid-template-columns:repeat(2,1fr);gap:6px;">
            <button class="btn secondary sm" @click="powerAction('lock')"><Power :size="12" /> 锁屏</button>
            <button class="btn secondary sm" @click="powerAction('sleep')">睡眠</button>
            <button class="btn ghost sm" @click="powerAction('restart')">重启</button>
            <button class="btn ghost sm" @click="powerAction('shutdown')">关机</button>
          </div>
        </div>

        <button class="btn primary full" style="margin-top:10px;" @click="disconnect">断开连接</button>
      </div>
    </aside>
  </div>
</template>

<style scoped>
.remote-root { position: relative; width: 100%; height: 100%; background: #000; overflow: hidden; user-select: none; }
.remote-video { width: 100%; height: 100%; object-fit: contain; display: block; }
.drop-overlay, .connecting-overlay {
  position: absolute; inset: 0; background: rgba(9, 9, 11, 0.86); color: #f4f4f5;
  display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 12px; z-index: 40;
}
.drop-box { border: 1px dashed #f4f4f5; padding: 24px 36px; font-size: 13px; }
.uu-top-anchor { position: absolute; top: 0; left: 50%; transform: translateX(-50%); z-index: 25; display: flex; flex-direction: column; align-items: center; }
.uu-handle {
  background: rgba(16, 16, 19, 0.88); color: #f4f4f5; border: 1px solid rgba(255, 255, 255, 0.25);
  border-top: none; border-radius: 0 0 2px 2px; padding: 4px 14px; font-size: 11px; display: flex; align-items: center; gap: 7px;
}
.uu-toolbar {
  margin-top: 6px; background: rgba(16, 16, 19, 0.94); border: 1px solid rgba(255, 255, 255, 0.25);
  border-radius: 2px; padding: 5px 8px; display: flex; align-items: center; gap: 4px;
}
.tb-tool {
  display: inline-flex; align-items: center; gap: 4px; padding: 5px 9px; border-radius: 2px;
  font-size: 11.5px; color: #a1a1aa; border: 1px solid transparent; white-space: nowrap;
}
.tb-tool:hover { color: #fff; background: rgba(255, 255, 255, 0.08); }
.tb-tool.active { background: #f4f4f5; color: #09090b; font-weight: 700; }
.tb-sep { width: 1px; height: 18px; background: rgba(255, 255, 255, 0.14); margin: 0 2px; }

.perf-hud {
  position: absolute; top: 10px; right: 10px; z-index: 22;
  background: rgba(9, 9, 11, 0.82); color: #f4f4f5; border: 1px solid rgba(255, 255, 255, 0.2);
  border-radius: 2px; padding: 5px 10px; display: flex; gap: 10px; font-size: 10.5px; cursor: pointer;
}

.float-ball {
  position: absolute; left: 12px; top: 50%; transform: translateY(-50%); z-index: 28;
  width: 44px; height: 44px; border-radius: 2px; background: #f4f4f5; color: #09090b;
  border: 1px solid #09090b; font-size: 10px; font-weight: 800;
}
.float-menu {
  position: absolute; left: 64px; top: 50%; transform: translateY(-50%); z-index: 28;
  background: rgba(16, 16, 19, 0.96); border: 1px solid rgba(255, 255, 255, 0.28); border-radius: 2px;
  padding: 8px; display: grid; grid-template-columns: repeat(3, 68px); gap: 6px;
}
.fm-item { padding: 7px 4px; border-radius: 2px; border: 1px solid rgba(255, 255, 255, 0.16); color: #e4e4e7; font-size: 11px; }
.fm-item.active { background: #f4f4f5; color: #09090b; font-weight: 700; }

.side-drawer {
  position: absolute; top: 0; right: 0; bottom: 0; width: min(320px, 92vw);
  background: var(--bg-1); border-left: 1px solid var(--line-strong); z-index: 50;
  display: flex; flex-direction: column; padding: 14px;
}
.drawer-head { display: flex; justify-content: space-between; align-items: center; border-bottom: 1px solid var(--line); padding-bottom: 10px; margin-bottom: 10px; }
.drawer-scroll { flex: 1; overflow-y: auto; padding-right: 4px; }
.info-kv { display: grid; grid-template-columns: 74px 1fr; gap: 4px 8px; font-size: 11px; color: var(--ink-2); padding: 8px; background: var(--bg-0); border: 1px solid var(--line); margin-bottom: 12px; }
.d-sec { border-top: 1px solid var(--line); padding-top: 10px; margin-top: 10px; }
.d-lbl { font-size: 10.5px; letter-spacing: 0.14em; color: var(--ink-3); margin-bottom: 8px; }
.file-list { flex: 1; overflow-y: auto; border: 1px solid var(--line); background: var(--bg-0); }
.file-row { display: flex; justify-content: space-between; align-items: center; padding: 7px 9px; border-bottom: 1px solid var(--line); font-size: 12px; cursor: pointer; }
.file-row:hover { background: var(--bg-2); }
.file-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1; margin-right: 6px; }
.task-list { margin-top: 8px; border-top: 1px solid var(--line); padding-top: 6px; display: flex; flex-direction: column; gap: 4px; }
</style>
