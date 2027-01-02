<script setup lang="ts">
import { ref, computed, defineAsyncComponent, onMounted, onBeforeUnmount, nextTick } from 'vue';
import {
  Volume2,
  VolumeX,
  FolderOpen,
  Keyboard,
  Power,
  Maximize2,
  X,
  Gamepad2,
  MousePointer2,
  Mouse,
  Hand,
  MoreHorizontal,
  RotateCcw,
  Lock,
  Unlock,
  ChevronLeft,
  ChevronRight,
  Shield,
  Clipboard,
  SlidersHorizontal,
  Settings2,
  Smartphone,
  Monitor,
  Zap,
} from 'lucide-vue-next';
import {
  state,
  persistPrefs,
  toast,
  getDevicePrivacyPref,
  setDevicePrivacyPref,
  DEFAULT_DOCK_PINNED,
  MAX_DOCK_PINNED,
  type DockActionId,
  type DeviceInfo,
} from '@/stores/app';
import { COMBO_KEY_GROUPS, COMBO_KEY_GROUPS_WITH_MOUSE, formatComboLabel, keyCodeToLabel } from '@/core/keys';
import { compressImageFileToBase64 } from '@/core/image_util';
import { PlumeClient, supportsWebRTCH265 } from '@/core/rtc.js';
import { PCInputController } from '@/core/input_pc.js';
import { TouchInputController } from '@/core/input_touch.js';
import { PhysicalGamepadController } from '@/core/input_gamepad.js';
import { FileTransferClient, formatBytes } from '@/core/file_transfer.js';
import { VirtualGamepadManager } from '@/core/keymap_editor.js';
import {
  setGlobalHotkeyHook,
  setRemoteMobileMode,
  setAndroidOrientation,
  hideAndroidSoftKeyboard,
  copyToClipboard,
  onHotkeyEvent,
  isWindowForeground,
  onWindowForegroundChange,
} from '@/bridge/native';
import type MobileKeyboardPanelType from './MobileKeyboardPanel.vue';

const VirtualMousePad = defineAsyncComponent(() => import('./VirtualMousePad.vue'));
const MobileKeyboardPanel = defineAsyncComponent(() => import('./MobileKeyboardPanel.vue'));

const props = defineProps<{
  client: InstanceType<typeof PlumeClient>;
  device: DeviceInfo;
  force: boolean;
}>();

const emit = defineEmits<{
  (e: 'exit'): void;
}>();

const touchStageEl = ref<HTMLElement | null>(null);
const videoEl = ref<HTMLVideoElement | null>(null);
const cursorEl = ref<HTMLElement | null>(null);
const padOverlayEl = ref<HTMLElement | null>(null);
const keyboardRef = ref<InstanceType<typeof MobileKeyboardPanelType> | null>(null);

// Inline Scheme A (CAD Reticle) SVG poster so Android WebView never shows its default gray play button.
const PRECONNECT_POSTER_URL =
  'data:image/svg+xml;charset=utf-8,' +
  encodeURIComponent(
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1280 720" preserveAspectRatio="xMidYMid slice">' +
      '<defs>' +
      '<pattern id="g" width="40" height="40" patternUnits="userSpaceOnUse">' +
      '<path d="M 40 0 L 0 0 0 40" fill="none" stroke="rgba(255,255,255,0.035)" stroke-width="1"/>' +
      '</pattern>' +
      '<radialGradient id="r" cx="50%" cy="50%" r="42%">' +
      '<stop offset="0%" stop-color="rgba(244,244,245,0.07)"/>' +
      '<stop offset="100%" stop-color="rgba(9,9,11,0)"/>' +
      '</radialGradient>' +
      '</defs>' +
      '<rect width="1280" height="720" fill="#09090b"/>' +
      '<rect width="1280" height="720" fill="url(#g)"/>' +
      '<rect width="1280" height="720" fill="url(#r)"/>' +
      '<g transform="translate(640,340)">' +
      '<circle r="68" fill="none" stroke="rgba(244,244,245,0.18)" stroke-width="1"/>' +
      '<path d="M-76,-62 L-76,-76 L-62,-76 M62,-76 L76,-76 L76,-62 M-76,62 L-76,76 L-62,76 M62,76 L76,76 L76,62" fill="none" stroke="rgba(244,244,245,0.45)" stroke-width="1.5"/>' +
      '<g transform="translate(-44,-44) scale(1.375)">' +
      '<polygon points="16,14 44,14 34,32 50,32 40,50 14,50 24,32" fill="none" stroke="#f4f4f5" stroke-width="2.6" stroke-linejoin="miter"/>' +
      '<circle cx="32" cy="32" r="2.6" fill="#f4f4f5"/>' +
      '</g></g>' +
      '<text x="640" y="458" text-anchor="middle" fill="rgba(244,244,245,0.72)" font-family="ui-monospace,Consolas,monospace" font-size="18" letter-spacing="5">PLUMEDESK</text>' +
      '</svg>',
  );

const connecting = ref(true);
const connectingText = ref('正在建立低延迟 WebRTC 连接...');
let connectingFallbackTimer: ReturnType<typeof setTimeout> | null = null;
let connectTimeoutTimer: ReturnType<typeof setTimeout> | null = null;
let disconnectedGraceTimer: ReturnType<typeof setTimeout> | null = null;
function clearConnectTimeoutTimer() {
  if (connectTimeoutTimer) {
    clearTimeout(connectTimeoutTimer);
    connectTimeoutTimer = null;
  }
}
function clearDisconnectedGraceTimer() {
  if (disconnectedGraceTimer) {
    clearTimeout(disconnectedGraceTimer);
    disconnectedGraceTimer = null;
  }
}
function startConnectTimeout() {
  clearConnectTimeoutTimer();
  connectTimeoutTimer = setTimeout(() => {
    connectTimeoutTimer = null;
    if (connecting.value) {
      toast('连接超时，请检查网络或重试');
      disconnect();
    }
  }, 20000);
}
function markFrameReady() {
  if (connectingFallbackTimer) {
    clearTimeout(connectingFallbackTimer);
    connectingFallbackTimer = null;
  }
  clearConnectTimeoutTimer();
  clearDisconnectedGraceTimer();
  connecting.value = false;
  nextTick(() => touchCtrl?.syncCursorPosition());
}
function scheduleFrameReadyFallback() {
  if (connectingFallbackTimer) clearTimeout(connectingFallbackTimer);
  connectingFallbackTimer = setTimeout(() => {
    connectingFallbackTimer = null;
    if (connecting.value) markFrameReady();
  }, 2500);
}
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
const privacyEnabled = ref(getDevicePrivacyPref(props.device.device_id));
const privacyMode = ref<'black' | 'brand' | 'image'>('black');
const privacyFit = ref<'cover' | 'contain' | 'center'>('cover');
const privacyHasImage = ref(false);
const privacyImgBusy = ref(false);
const virtualDisplay = ref(false);
const pointerLocked = ref(false);
const screenLocked = ref(false);
const unlockConfigured = ref(false);
const autoUnlockEnabled = ref(false);
const secureDesktopOK = ref(true);
const unlockModalOpen = ref(false);
const unlockPasswordInput = ref('');
const unlockSaveCred = ref(true);
const unlockAutoAfterSave = ref(true);
const unlockBusy = ref(false);
const unlockConfigMode = ref<'unlock' | 'save'>('unlock');
const monitors = ref<Array<{ index: number; name: string; width: number; height: number; is_primary: boolean }>>([]);
const monitorIndex = ref(0);
const scaleHeight = ref(state.prefs.scaleHeight);
const codec = ref(state.prefs.codec);
const hevcSupported = ref(Boolean(props.device.hevc_supported));

const gamepadOn = ref(false);
const padEditing = ref(false);
const physPadCount = ref(0);
const physPadAvail = ref<boolean | null>(null);

// Virtual gamepad reactive snapshot & add-button modal state
type PadShape = 'circle' | 'square' | 'pill' | 'diamond';
type PadItemKind = 'key' | 'mouse' | 'macro';
interface PadSelectedInfo {
  id: string;
  kind: string;
  label: string;
  shape: PadShape | null;
  scale: number;
  opacity: number;
}
interface PadSnapshot {
  profiles: Array<{ id: string; name: string }>;
  activeProfileId: string;
  camEnabled: boolean;
  camSens: number;
  selected: PadSelectedInfo | null;
}
const padState = ref<PadSnapshot>({
  profiles: [],
  activeProfileId: 'fps_default',
  camEnabled: true,
  camSens: 1.4,
  selected: null,
});
const padAddModalOpen = ref(false);
const padAddKind = ref<PadItemKind>('key');
const padAddSingleCode = ref('KeyE');
const padAddSingleLabel = ref('E');
const padAddMouseBtn = ref(0);
const padAddMouseLabel = ref('LMB');
const padAddMacroSeq = ref<string[]>(['KeyA', 'KeyD']);
const padAddMacroTrigger = ref<'hold' | 'tap'>('hold');
const padAddShape = ref<PadShape>('circle');
const padAddCustomLabel = ref('');

const PAD_SHAPES: Array<{ value: PadShape; title: string }> = [
  { value: 'circle', title: '圆形' },
  { value: 'square', title: '方形' },
  { value: 'pill', title: '胶囊' },
  { value: 'diamond', title: '菱形' },
];
const PAD_KEY_GROUPS = COMBO_KEY_GROUPS;
const PAD_MACRO_PRESETS: Array<{ label: string; seq: string[]; trigger: 'hold' | 'tap' }> = [
  { label: 'A+D', seq: ['KeyA', 'KeyD'], trigger: 'hold' },
  { label: 'W+Shift', seq: ['KeyW', 'ShiftLeft'], trigger: 'hold' },
  { label: 'E+LMB', seq: ['KeyE', 'mouse:0'], trigger: 'hold' },
  { label: 'Ctrl+C', seq: ['ControlLeft', 'KeyC'], trigger: 'tap' },
  { label: 'Ctrl+V', seq: ['ControlLeft', 'KeyV'], trigger: 'tap' },
  { label: 'Alt+Tab', seq: ['AltLeft', 'Tab'], trigger: 'tap' },
  { label: 'Ctrl+Shift+Esc', seq: ['ControlLeft', 'ShiftLeft', 'Escape'], trigger: 'tap' },
];
const padAddPreviewCode = computed(() => {
  if (padAddKind.value === 'key') return padAddSingleCode.value;
  if (padAddKind.value === 'mouse') return `mouse:${padAddMouseBtn.value}`;
  return padAddMacroSeq.value.join('+');
});
const padAddPreviewLabel = computed(() => {
  const custom = padAddCustomLabel.value.trim();
  if (custom) return custom;
  if (padAddKind.value === 'key') return padAddSingleLabel.value;
  if (padAddKind.value === 'mouse') return padAddMouseLabel.value;
  return formatComboLabel(padAddMacroSeq.value);
});

// File transfer state
const fileReady = ref(false);
const fileCurPath = ref('');
const fileParentPath = ref('');
const fileShortcuts = ref<Array<{ name: string; path: string }>>([]);
const fileEntries = ref<Array<{ name: string; path: string; is_dir: boolean; size: number }>>([]);
const fileTasks = ref<Array<{ id: string; dir: string; name: string; done: number; total: number; speedMBs: number; status: string; error?: string }>>([]);

// Touch detection (do not treat touch-screen Windows laptops in desktop browsers as mobile)
const isTouch =
  state.platform === 'android' ||
  (state.platform !== 'pc' &&
    typeof window !== 'undefined' &&
    Boolean(window.matchMedia?.('(pointer: coarse)').matches));

// Mobile UU-style toolbar, virtual mouse, keyboard & viewport state
const dockExpanded = ref(true);
const moreMenuOpen = ref(false);
const dockTopPct = ref(46);
const virtualMouseOpen = ref(false);
const dragLocked = ref(false);
const cursorVisible = ref(false);
const cursorShape = ref('default');
const cursorDragging = ref(false);
const keyboardOpen = ref(false);
const keyboardMode = ref<'phone' | 'pc'>('phone');
const panMode = ref(false);
const isLandscape = ref(true);
const gestureHintVisible = ref(isTouch);
const imeHeightPx = ref(0);
const imeOffsetPx = ref(0);
const nativeImeResized = ref(false);

// Draggable & collapsible top-right perf HUD
const HUD_POS_KEY = 'plume_hud_pos';
const HUD_COLLAPSED_KEY = 'plume_hud_collapsed';
const hudEl = ref<HTMLElement | null>(null);
const hudCollapsed = ref(localStorage.getItem(HUD_COLLAPSED_KEY) === '1');
const hudPos = ref<{ x: number; y: number } | null>((() => {
  try {
    const raw = localStorage.getItem(HUD_POS_KEY);
    if (!raw) return null;
    const obj = JSON.parse(raw) as { x?: number; y?: number };
    if (typeof obj.x === 'number' && typeof obj.y === 'number') {
      return { x: obj.x, y: obj.y };
    }
  } catch {}
  return null;
})());

const hudStyle = computed(() => {
  if (!hudPos.value) return undefined;
  return {
    left: `${hudPos.value.x}px`,
    top: `${hudPos.value.y}px`,
    right: 'auto',
  };
});

function clampHudPos() {
  if (!hudPos.value) return;
  const w = hudEl.value?.offsetWidth || (hudCollapsed.value ? 86 : 220);
  const h = hudEl.value?.offsetHeight || 28;
  const maxX = Math.max(4, window.innerWidth - w - 4);
  const maxY = Math.max(4, window.innerHeight - h - 4);
  hudPos.value = {
    x: Math.max(4, Math.min(maxX, hudPos.value.x)),
    y: Math.max(4, Math.min(maxY, hudPos.value.y)),
  };
}

let hudDragActive = false;
let hudDragMoved = false;
let hudPointerId: number | null = null;
let hudSuppressBodyClickUntil = 0;
let hudDragStartX = 0;
let hudDragStartY = 0;
let hudOrigX = 0;
let hudOrigY = 0;

function onHudPointerDown(e: PointerEvent) {
  if (e.pointerType === 'mouse' && e.button !== 0) return;
  if ((e.target as HTMLElement | null)?.closest('.hud-fold-btn')) return;
  hudDragActive = true;
  hudDragMoved = false;
  hudPointerId = e.pointerId;
  hudDragStartX = e.clientX;
  hudDragStartY = e.clientY;
  const rect = hudEl.value?.getBoundingClientRect();
  hudOrigX = rect ? rect.left : Math.max(4, window.innerWidth - 220);
  hudOrigY = rect ? rect.top : 8;
}

function onHudPointerMove(e: PointerEvent) {
  if (!hudDragActive || (hudPointerId !== null && e.pointerId !== hudPointerId)) return;
  const dx = e.clientX - hudDragStartX;
  const dy = e.clientY - hudDragStartY;
  if (!hudDragMoved && Math.hypot(dx, dy) > 8) {
    hudDragMoved = true;
    try {
      hudEl.value?.setPointerCapture?.(e.pointerId);
    } catch {}
  }
  if (!hudDragMoved) return;
  hudPos.value = { x: hudOrigX + dx, y: hudOrigY + dy };
  clampHudPos();
}

function onHudPointerUp(e: PointerEvent) {
  if (!hudDragActive || (hudPointerId !== null && e.pointerId !== hudPointerId)) return;
  const wasDragged = hudDragMoved;
  hudDragActive = false;
  hudDragMoved = false;
  hudPointerId = null;
  try {
    hudEl.value?.releasePointerCapture?.(e.pointerId);
  } catch {}
  if (wasDragged && hudPos.value) {
    hudSuppressBodyClickUntil = performance.now() + 250;
    clampHudPos();
    try {
      localStorage.setItem(HUD_POS_KEY, JSON.stringify(hudPos.value));
    } catch {}
  }
}

function toggleHudCollapsed(e?: MouseEvent) {
  hudCollapsed.value = !hudCollapsed.value;
  try {
    localStorage.setItem(HUD_COLLAPSED_KEY, hudCollapsed.value ? '1' : '0');
  } catch {}
  (e?.currentTarget as HTMLElement | null)?.blur?.();
  nextTick(() => clampHudPos());
}

function onHudBodyClick() {
  if (performance.now() < hudSuppressBodyClickUntil) return;
  drawerOpen.value = !drawerOpen.value;
}

function onWindowResize() {
  clampHudPos();
  updateWebImeOffset();
  nextTick(() => touchCtrl?.syncCursorPosition());
}

function updateWebImeOffset() {
  if (nativeImeResized.value) {
    imeOffsetPx.value = 0;
    return;
  }
  const vv = window.visualViewport;
  if (!vv) {
    imeOffsetPx.value = 0;
    return;
  }
  const gap = Math.max(0, Math.round(window.innerHeight - (vv.height + vv.offsetTop)));
  imeOffsetPx.value = gap > 80 ? gap : 0;
}

function triggerSAS() {
  props.client.sendSAS();
  sendCombo('ControlLeft+AltLeft+Delete');
}

function openUnlockModal(mode: 'unlock' | 'save' = 'unlock') {
  unlockConfigMode.value = mode;
  unlockPasswordInput.value = '';
  unlockSaveCred.value = mode === 'save' ? true : !unlockConfigured.value;
  unlockAutoAfterSave.value = true;
  unlockModalOpen.value = true;
}

function triggerQuickUnlock() {
  if (unlockBusy.value) return;
  unlockBusy.value = true;
  props.client.sendUnlockNow('', false);
  toast('正在尝试自动解锁...');
}

function submitUnlockModal() {
  const pw = unlockPasswordInput.value;
  if (!pw) {
    toast('请输入 Windows 登录密码或 PIN');
    return;
  }
  unlockBusy.value = true;
  if (unlockConfigMode.value === 'save') {
    props.client.sendUnlockConfig({ secret: pw, autoUnlock: unlockAutoAfterSave.value });
  } else {
    props.client.sendUnlockNow(pw, unlockSaveCred.value, unlockSaveCred.value ? unlockAutoAfterSave.value : undefined);
    toast('正在尝试解锁...');
  }
  unlockPasswordInput.value = '';
  unlockModalOpen.value = false;
}

function toggleAutoUnlockPref(ev: Event) {
  const input = ev.target as HTMLInputElement;
  const next = input.checked;
  if (next && !unlockConfigured.value) {
    input.checked = false;
    openUnlockModal('save');
    toast('请先设置本地加密的解锁密码');
    return;
  }
  autoUnlockEnabled.value = next;
  props.client.sendUnlockConfig({ autoUnlock: next });
}

function clearSavedUnlockCred() {
  if (!confirm('确定清除被控端本地保存的自动解锁凭证吗？')) return;
  props.client.sendUnlockConfig({ clear: true });
}

const vpZoom = ref(1);
const vpPanX = ref(0);
const vpPanY = ref(0);

const videoTransformStyle = computed(() => {
  if (vpZoom.value === 1 && vpPanX.value === 0 && vpPanY.value === 0) {
    return undefined;
  }
  return {
    transform: `translate3d(${vpPanX.value}px, ${vpPanY.value}px, 0) scale(${vpZoom.value})`,
    willChange: 'transform',
  };
});

interface ClickRipple {
  id: number;
  x: number;
  y: number;
  kind: 'left' | 'right' | 'double' | 'middle';
}
const ripples = ref<ClickRipple[]>([]);
let rippleSeq = 0;

function spawnRipple(x: number, y: number, kind: string) {
  const k: ClickRipple['kind'] =
    kind === 'right' ? 'right' : kind === 'double' ? 'double' : kind === 'middle' ? 'middle' : 'left';
  const id = ++rippleSeq;
  ripples.value.push({ id, x, y, kind: k });
  setTimeout(() => {
    ripples.value = ripples.value.filter((r) => r.id !== id);
  }, 420);
}

// Dock vertical drag
let dockDragging = false;
let dockStartY = 0;
let dockStartTopPct = 46;
function onDockDragStart(e: TouchEvent) {
  if (e.changedTouches.length === 0) return;
  dockDragging = true;
  dockStartY = e.changedTouches[0].clientY;
  dockStartTopPct = dockTopPct.value;
}
function onDockDragMove(e: TouchEvent) {
  if (!dockDragging || e.changedTouches.length === 0) return;
  const dy = e.changedTouches[0].clientY - dockStartY;
  const next = dockStartTopPct + (dy / Math.max(1, window.innerHeight)) * 100;
  dockTopPct.value = Math.max(14, Math.min(82, next));
}
function onDockDragEnd() {
  dockDragging = false;
}

let dragCounter = 0;
let pcInput: InstanceType<typeof PCInputController> | null = null;
let touchCtrl: InstanceType<typeof TouchInputController> | null = null;
let physGamepad: InstanceType<typeof PhysicalGamepadController> | null = null;
let padManager: InstanceType<typeof VirtualGamepadManager> | null = null;
let fileClient: InstanceType<typeof FileTransferClient> | null = null;
let offHotkey: (() => void) | null = null;
let offForeground: (() => void) | null = null;
let gestureHintTimer: ReturnType<typeof setTimeout> | null = null;
let lastClipText = '';
let pendingClipText = '';
let onTrackFn: ((s: MediaStream) => void) | null = null;

function isSessionActive() {
  return state.view === 'remote' && !drawerOpen.value && !filePanelOpen.value && !unlockModalOpen.value;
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
  if (codec.value === 'h265' && (!hevcSupported.value || !supportsWebRTCH265())) {
    toast('当前设备或浏览器不支持 WebRTC H.265，保持 H.264');
    codec.value = 'h264';
    state.prefs.codec = 'h264';
    persistPrefs();
    return;
  }
  state.prefs.codec = codec.value;
  persistPrefs();
  props.client.startSession(props.device.device_id, {
    codec: codec.value,
  });
  connecting.value = true;
  connectingText.value = `正在协商 ${codec.value.toUpperCase()} 编码...`;
  clearDisconnectedGraceTimer();
  startConnectTimeout();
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
  setDevicePrivacyPref(props.device.device_id, privacyEnabled.value);
  props.client.sendCtrl({ type: 'privacy', privacy_enabled: privacyEnabled.value });
  toast(privacyEnabled.value ? '已开启隐私屏（重连自动保持，断开后自动锁屏）' : '已关闭隐私屏');
}

function setRemotePrivacyMode(mode: 'black' | 'brand' | 'image') {
  if (mode === 'image' && !privacyHasImage.value) {
    toast('请先上传一张自定义图片');
    return;
  }
  privacyMode.value = mode;
  props.client.sendCtrl({ type: 'privacy_image', privacy_mode: mode, privacy_fit: privacyFit.value });
}

function setRemotePrivacyFit(fit: 'cover' | 'contain' | 'center') {
  privacyFit.value = fit;
  props.client.sendCtrl({ type: 'privacy_image', privacy_mode: privacyMode.value, privacy_fit: fit });
}

async function onUploadRemotePrivacyImage(ev: Event) {
  const input = ev.target as HTMLInputElement;
  const file = input.files?.[0];
  input.value = '';
  if (!file || privacyImgBusy.value) return;
  privacyImgBusy.value = true;
  try {
    const comp = await compressImageFileToBase64(file, 1920, 0.85);
    const chunkSize = 24 * 1024;
    const total = Math.ceil(comp.base64.length / chunkSize);
    if (total > 256) {
      toast('图片过大，请选择更小的图片');
      return;
    }
    for (let i = 0; i < total; i++) {
      const slice = comp.base64.slice(i * chunkSize, (i + 1) * chunkSize);
      await props.client.sendCtrlWithBackpressure({
        type: 'privacy_image',
        privacy_fit: privacyFit.value,
        privacy_image_b64: slice,
        privacy_seq: i,
        privacy_total: total,
      });
    }
    toast(`已发送隐私屏图片 (${comp.width}×${comp.height})，等待主机生效...`);
  } catch (e) {
    toast(e instanceof Error ? e.message : '上传隐私屏图片失败');
  } finally {
    privacyImgBusy.value = false;
  }
}

function clearRemotePrivacyImage() {
  privacyMode.value = 'black';
  privacyHasImage.value = false;
  props.client.sendCtrl({ type: 'privacy_image', privacy_clear: true });
  toast('已清除隐私屏图片，恢复默认黑屏');
}

// Customizable floating quick dock (max 6 pinned above "更多")
const dockEditorOpen = ref(false);
const ALL_DOCK_ACTIONS: Array<{ id: DockActionId; label: string }> = [
  { id: 'keyboard', label: '键盘' },
  { id: 'mouse', label: '鼠标' },
  { id: 'touchMode', label: '触控板/直触' },
  { id: 'pan', label: '移屏' },
  { id: 'gamepad', label: '虚拟手柄' },
  { id: 'padEdit', label: '编辑键位' },
  { id: 'orientation', label: '横竖屏' },
  { id: 'reset', label: '复位画面' },
  { id: 'files', label: '文件传输' },
  { id: 'drawer', label: '更多设置' },
  { id: 'mute', label: '声音/静音' },
  { id: 'clip', label: '同步剪贴' },
  { id: 'pcKb', label: '电脑键盘' },
  { id: 'privacy', label: '隐私屏' },
  { id: 'cad', label: 'CAD' },
];
const dockPinnedIds = computed<DockActionId[]>(() => {
  const saved = state.prefs.dockPinnedIds;
  if (Array.isArray(saved) && saved.length > 0) {
    const valid = saved.filter((id) => ALL_DOCK_ACTIONS.some((a) => a.id === id));
    return valid.slice(0, MAX_DOCK_PINNED);
  }
  return [...DEFAULT_DOCK_PINNED];
});
const dockMoreIds = computed<DockActionId[]>(() => {
  const pinned = new Set(dockPinnedIds.value);
  return ALL_DOCK_ACTIONS.map((a) => a.id).filter((id) => !pinned.has(id));
});
const dockOrderedConfig = computed(() => {
  const pinned = dockPinnedIds.value;
  const pinnedSet = new Set(pinned);
  const rest = ALL_DOCK_ACTIONS.filter((a) => !pinnedSet.has(a.id));
  const pinnedObjs = pinned.map((id) => ALL_DOCK_ACTIONS.find((a) => a.id === id)!).filter(Boolean);
  return [
    ...pinnedObjs.map((a) => ({ ...a, pinned: true })),
    ...rest.map((a) => ({ ...a, pinned: false })),
  ];
});

function getDockShortLabel(id: DockActionId): string {
  switch (id) {
    case 'keyboard': return '键盘';
    case 'mouse': return '鼠标';
    case 'touchMode': return state.prefs.touchMode === 'trackpad' ? '触控板' : '直触';
    case 'pan': return panMode.value ? '移屏中' : '移屏';
    case 'gamepad': return '手柄';
    case 'padEdit': return '改键位';
    case 'orientation': return isLandscape.value ? '切竖屏' : '切横屏';
    case 'reset': return '复位';
    case 'files': return '文件';
    case 'drawer': return '设置';
    case 'mute': return audioMuted.value ? '开声' : '静音';
    case 'clip': return '剪贴板';
    case 'pcKb': return 'PC键';
    case 'privacy': return '隐私屏';
    case 'cad': return 'CAD';
  }
}

function getDockMenuLabel(id: DockActionId): string {
  switch (id) {
    case 'keyboard': return '手机键盘';
    case 'mouse': return '虚拟鼠标';
    case 'touchMode': return state.prefs.touchMode === 'trackpad' ? '切为直触' : '切为触控板';
    case 'pan': return panMode.value ? '退出移屏' : '移屏模式';
    case 'gamepad': return '虚拟手柄';
    case 'padEdit': return '编辑键位';
    case 'orientation': return isLandscape.value ? '切竖屏' : '切横屏';
    case 'reset': return '复位画面';
    case 'files': return '文件传输';
    case 'drawer': return '更多设置';
    case 'mute': return audioMuted.value ? '开声音' : '静音';
    case 'clip': return '同步剪贴';
    case 'pcKb': return '电脑键盘';
    case 'privacy': return privacyEnabled.value ? '关隐私屏' : '隐私屏';
    case 'cad': return 'CAD';
  }
}

function isDockActionActive(id: DockActionId): boolean {
  if (id === 'keyboard') return keyboardOpen.value;
  if (id === 'mouse') return virtualMouseOpen.value;
  if (id === 'touchMode') return state.prefs.touchMode === 'trackpad';
  if (id === 'pan') return panMode.value;
  if (id === 'gamepad') return gamepadOn.value;
  if (id === 'padEdit') return padEditing.value;
  if (id === 'privacy') return privacyEnabled.value;
  return false;
}

function triggerDockAction(id: DockActionId, closeMenu = false) {
  if (closeMenu && id !== 'mute') moreMenuOpen.value = false;
  switch (id) {
    case 'keyboard': toggleKeyboard(); break;
    case 'mouse': toggleVirtualMouse(); break;
    case 'touchMode': toggleTouchModeQuick(); break;
    case 'pan': togglePanMode(); break;
    case 'gamepad': toggleVirtualPad(); break;
    case 'padEdit': togglePadEdit(); break;
    case 'orientation': toggleOrientation(); break;
    case 'reset': onResetViewport(); break;
    case 'files': filePanelOpen.value = true; break;
    case 'drawer': drawerOpen.value = true; break;
    case 'mute': toggleAudioMute(); break;
    case 'clip': void pullClipboard(); break;
    case 'pcKb': openKeyboard('pc'); break;
    case 'privacy': togglePrivacy(); break;
    case 'cad': triggerSAS(); break;
  }
}

function toggleDockPin(id: DockActionId) {
  const cur = [...dockPinnedIds.value];
  const idx = cur.indexOf(id);
  if (idx >= 0) {
    if (cur.length <= 1) {
      toast('快捷栏至少保留 1 项');
      return;
    }
    cur.splice(idx, 1);
  } else {
    if (cur.length >= MAX_DOCK_PINNED) {
      toast(`「更多」上方最多显示 ${MAX_DOCK_PINNED} 项`);
      return;
    }
    cur.push(id);
  }
  state.prefs.dockPinnedIds = cur;
  persistPrefs();
}

function moveDockPin(id: DockActionId, dir: -1 | 1) {
  const cur = [...dockPinnedIds.value];
  const idx = cur.indexOf(id);
  if (idx < 0) return;
  const ni = idx + dir;
  if (ni < 0 || ni >= cur.length) return;
  [cur[idx], cur[ni]] = [cur[ni], cur[idx]];
  state.prefs.dockPinnedIds = cur;
  persistPrefs();
}

function resetDockPins() {
  state.prefs.dockPinnedIds = [...DEFAULT_DOCK_PINNED];
  persistPrefs();
  toast('已恢复默认快捷栏');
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
  toast(m === 'trackpad' ? '已切换：触控板鼠标' : '已切换：直触点击');
}

function toggleTouchModeQuick() {
  setTouchMode(state.prefs.touchMode === 'trackpad' ? 'direct' : 'trackpad');
}

function closeVirtualMouse() {
  virtualMouseOpen.value = false;
  if (dragLocked.value) {
    dragLocked.value = false;
    touchCtrl?.setDragLock(false);
  }
}

function toggleVirtualMouse() {
  if (virtualMouseOpen.value) {
    closeVirtualMouse();
    return;
  }
  virtualMouseOpen.value = true;
  if (state.prefs.touchMode !== 'trackpad') {
    setTouchMode('trackpad');
  } else {
    cursorVisible.value = true;
  }
}

function toggleDragLock() {
  dragLocked.value = !dragLocked.value;
  touchCtrl?.setDragLock(dragLocked.value);
}

function syncPanFreeSpace() {
  if (!touchCtrl) return;
  if (keyboardOpen.value) {
    const panelH = keyboardRef.value?.getPanelHeight() || (keyboardMode.value === 'pc' ? 255 : 112);
    touchCtrl.setFreePan(true, Math.max(panelH, 160));
    const visH = Math.max(80, window.innerHeight - panelH);
    touchCtrl.focusCursorInVisibleArea(visH);
  } else if (vpZoom.value > 1.01 || panMode.value) {
    touchCtrl.setFreePan(panMode.value, panMode.value ? 120 : 0);
  } else {
    touchCtrl.setFreePan(false, 0);
  }
}

function openKeyboard(nextMode?: 'phone' | 'pc') {
  if (nextMode) keyboardMode.value = nextMode;
  keyboardOpen.value = true;
  moreMenuOpen.value = false;
  panMode.value = true;
  nextTick(() => {
    syncPanFreeSpace();
    if (keyboardMode.value === 'phone') {
      keyboardRef.value?.focusPhoneIfNeeded();
    }
  });
}

function closeKeyboard() {
  keyboardOpen.value = false;
  panMode.value = false;
  hideAndroidSoftKeyboard();
  if (touchCtrl) {
    touchCtrl.setFreePan(false, 0);
    touchCtrl.resetViewport();
  }
}

function toggleKeyboard() {
  if (keyboardOpen.value) {
    closeKeyboard();
  } else {
    openKeyboard();
  }
}

function onKeyboardModeChange(m: 'phone' | 'pc') {
  keyboardMode.value = m;
  nextTick(() => {
    syncPanFreeSpace();
  });
}

function togglePanMode() {
  panMode.value = !panMode.value;
  touchCtrl?.setFreePan(panMode.value || keyboardOpen.value, keyboardOpen.value ? 220 : 120);
  toast(panMode.value ? '单指滑动：移动画面' : '单指滑动：移动鼠标');
}

function onZoomStep(factor: number) {
  touchCtrl?.zoomBy(factor);
}

function onResetViewport() {
  touchCtrl?.resetViewport();
}

function toggleOrientation() {
  isLandscape.value = !isLandscape.value;
  setAndroidOrientation(isLandscape.value ? 'landscape' : 'portrait_lock');
  toast(isLandscape.value ? '已切换：横屏' : '已切换：竖屏');
  setTimeout(() => touchCtrl?.syncCursorPosition(), 260);
}

function toggleVirtualPad() {
  gamepadOn.value = !gamepadOn.value;
  padManager?.setVisible(gamepadOn.value);
  if (!gamepadOn.value) {
    padEditing.value = false;
    padAddModalOpen.value = false;
  }
}

function togglePadEdit() {
  if (!gamepadOn.value) {
    gamepadOn.value = true;
    padManager?.setVisible(true);
  }
  padEditing.value = !padEditing.value;
  if (!padEditing.value) padAddModalOpen.value = false;
  padManager?.setEditing(padEditing.value);
}

function onPadProfileChange(ev: Event) {
  const id = (ev.target as HTMLSelectElement).value;
  padManager?.setProfile(id);
}

function onPadNewProfile() {
  const name = prompt('输入新键位方案名称：', `自定义方案 ${padState.value.profiles.length + 1}`);
  if (!name) return;
  padManager?.createProfile(name);
}

function onPadToggleMacroKey(code: string) {
  if (padAddMacroSeq.value.includes(code)) {
    padAddMacroSeq.value = padAddMacroSeq.value.filter((k) => k !== code);
  } else if (padAddMacroSeq.value.length < 6) {
    padAddMacroSeq.value = [...padAddMacroSeq.value, code];
  } else {
    toast('组合键最多支持 6 个按键');
  }
}

function onPadApplyMacroPreset(preset: { seq: string[]; trigger: 'hold' | 'tap' }) {
  padAddMacroSeq.value = [...preset.seq];
  padAddMacroTrigger.value = preset.trigger;
}

function onPadConfirmAdd() {
  if (padAddKind.value === 'macro' && padAddMacroSeq.value.length === 0) {
    toast('请至少选择一个按键');
    return;
  }
  const label = padAddPreviewLabel.value;
  const spec: Record<string, unknown> = {
    kind: padAddKind.value,
    label,
    shape: padAddShape.value,
  };
  if (padAddKind.value === 'key') {
    spec.code = padAddSingleCode.value;
  } else if (padAddKind.value === 'mouse') {
    spec.mouse = padAddMouseBtn.value;
  } else {
    spec.macro = padAddPreviewCode.value;
    spec.triggerMode = padAddMacroTrigger.value;
  }
  padManager?.addItem(spec);
  padAddCustomLabel.value = '';
  padAddModalOpen.value = false;
  toast(`已添加按钮「${label}」`);
}

function onPadEditDone() {
  padEditing.value = false;
  padAddModalOpen.value = false;
  padManager?.setEditing(false);
  toast('键位布局已保存');
}

function sendKeyEvent(payload: { code: string; down: boolean }) {
  props.client.sendKey(payload.code, payload.down);
}

function sendCombo(combo: string) {
  const keys = combo.split('+');
  keys.forEach((k) => props.client.sendKey(k, true));
  setTimeout(() => [...keys].reverse().forEach((k) => props.client.sendKey(k, false)), 50);
  toast(`已发送 ${combo.replace(/Left/g, '').replace(/Key/g, '')}`);
}

function sendTextRaw(text: string) {
  if (!text) return;
  props.client.sendCtrl({ type: 'type_text', text });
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

function onDragEnter() {
  dragCounter++;
  dropActive.value = true;
}

function onDragLeave() {
  dragCounter = Math.max(0, dragCounter - 1);
  if (dragCounter === 0) dropActive.value = false;
}

function onDropFile(ev: DragEvent) {
  ev.preventDefault();
  dragCounter = 0;
  dropActive.value = false;
  if (ev.dataTransfer?.files?.length) {
    filePanelOpen.value = true;
    void fileClient?.uploadFiles(ev.dataTransfer.files, fileCurPath.value);
  }
}

function retryPendingClipboard() {
  if (!pendingClipText) return;
  const text = pendingClipText;
  pendingClipText = '';
  void copyToClipboard(text).then((ok) => {
    if (ok) toast('已同步远端剪贴板');
  });
}

function openFileDir(path: string) {
  fileClient?.listDir(path);
}

function disconnect() {
  keyboardRef.value?.releaseAllMods();
  hideAndroidSoftKeyboard();
  props.client.stopSession(true);
  emit('exit');
}

let hostResW = Number(props.device.width) || 0;
let hostResH = Number(props.device.height) || 0;
function getFallbackSize() {
  return hostResW > 0 && hostResH > 0 ? { width: hostResW, height: hostResH } : null;
}

function handlePointerLockChange() {
  pointerLocked.value = document.pointerLockElement === videoEl.value;
  if (!isTouch && !pointerLocked.value) {
    cursorVisible.value = false;
  }
}

onMounted(async () => {
  await nextTick();
  setRemoteMobileMode(true);
  if (state.platform === 'pc' && state.prefs.globalHotkeys) {
    void setGlobalHotkeyHook(true);
  }

  if (isTouch) {
    gestureHintTimer = setTimeout(() => {
      gestureHintVisible.value = false;
    }, 4500);
  }

  // Android IME height notification for smart viewport scaling & cursor focusing
  window.__plumeOnImeHeight = (heightPx: number, containerResized?: boolean) => {
    imeHeightPx.value = Math.max(0, Number(heightPx) || 0);
    if (containerResized) {
      nativeImeResized.value = true;
      imeOffsetPx.value = 0;
    } else {
      updateWebImeOffset();
    }
    nextTick(() => {
      clampHudPos();
      if (keyboardOpen.value && imeHeightPx.value > 40) {
        if (touchCtrl && vpZoom.value < 1.35 && window.innerHeight < 360) {
          touchCtrl.setViewport(1.5, vpPanX.value, vpPanY.value);
        }
        syncPanFreeSpace();
      } else {
        touchCtrl?.syncCursorPosition();
      }
    });
  };

  window.addEventListener('resize', onWindowResize);
  window.visualViewport?.addEventListener('resize', onWindowResize);
  window.visualViewport?.addEventListener('scroll', updateWebImeOffset);
  nextTick(() => clampHudPos());

  // Android hardware back closes overlays step-by-step before exiting session
  window.__plumeOnBackPressed = () => {
    if (dockEditorOpen.value) {
      dockEditorOpen.value = false;
      return true;
    }
    if (padAddModalOpen.value) {
      padAddModalOpen.value = false;
      return true;
    }
    if (unlockModalOpen.value) {
      unlockModalOpen.value = false;
      return true;
    }
    if (keyboardOpen.value) {
      closeKeyboard();
      return true;
    }
    if (filePanelOpen.value) {
      filePanelOpen.value = false;
      return true;
    }
    if (drawerOpen.value) {
      drawerOpen.value = false;
      return true;
    }
    if (moreMenuOpen.value) {
      moreMenuOpen.value = false;
      return true;
    }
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
      getFallbackSize,
      disableMouse: isTouch,
      shouldIgnoreMetaKeys: () => state.platform === 'pc' && !state.prefs.globalHotkeys,
      onBeforePaste: () => {
        if (!state.prefs.autoClip) return;
        return navigator.clipboard?.readText?.().then((t) => {
          if (t && t !== lastClipText) {
            lastClipText = t;
            props.client.sendCtrl({ type: 'clipboard_set', text: t });
          }
        }).catch(() => {});
      },
    });
  }

  if (touchStageEl.value && videoEl.value && cursorEl.value) {
    touchCtrl = new TouchInputController(
      touchStageEl.value,
      videoEl.value,
      cursorEl.value,
      props.client,
      isSessionActive,
      {
        getFallbackSize,
        getPanMode: () => panMode.value,
        onViewportChange(vp: { zoom: number; panX: number; panY: number }) {
          vpZoom.value = vp.zoom;
          vpPanX.value = vp.panX;
          vpPanY.value = vp.panY;
          nextTick(() => touchCtrl?.syncCursorPosition());
        },
        onClickFeedback(fb: { x: number; y: number; kind: string }) {
          spawnRipple(fb.x, fb.y, fb.kind);
        },
        onCursorStateChange(st: { visible: boolean; shape: string; dragging: boolean }) {
          cursorVisible.value = st.visible;
          cursorShape.value = st.shape;
          cursorDragging.value = st.dragging;
        },
      },
    );
    if (isTouch) {
      touchCtrl.setMode(state.prefs.touchMode);
    }
    void touchCtrl.requestWakeLock();
  }

  physGamepad = new PhysicalGamepadController(props.client, isSessionActive, {
    onStateChange(info: { count: number }) {
      physPadCount.value = info.count;
    },
  });
  physGamepad.setEnabled(state.prefs.physicalGamepad);
  physPadCount.value = physGamepad.connectedNames.length;

  if (isTouch && padOverlayEl.value) {
    try {
      padManager = new VirtualGamepadManager(
        padOverlayEl.value,
        null,
        props.client,
        (m: string) => toast(m),
        (snap: PadSnapshot) => {
          padState.value = snap;
        },
      );
      padState.value = padManager.getSnapshot();
    } catch (e) {
      console.warn('VirtualGamepadManager init failed', e);
    }
  }

  if (state.platform === 'pc') {
    offHotkey = onHotkeyEvent(({ code, down }) => {
      pcInput?.handleExternalKey(code, down);
    });
    offForeground = onWindowForegroundChange((fg) => {
      pcInput?.setNativeForeground(fg);
    });
    void isWindowForeground().then((fg) => {
      pcInput?.setNativeForeground(fg);
    });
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
      props.client.sendAudioEnabled(false);
      videoEl.value.play().catch(() => {});
      toast('浏览器限制自动播放声音，点击声音图标开启');
    });
    if (videoEl.value.readyState >= 2) {
      markFrameReady();
    } else {
      scheduleFrameReadyFallback();
    }
  };

  props.client.h.onCtrlOpen = () => {
    sendModeUpdate();
    props.client.sendAudioEnabled(!audioMuted.value);
    if (getDevicePrivacyPref(props.device.device_id)) {
      privacyEnabled.value = true;
      props.client.sendCtrl({ type: 'privacy', privacy_enabled: true });
    }
  };
  props.client.h.onTrack = onTrackFn;
  props.client.h.onRTCState = (st: string) => {
    if (st === 'connecting') {
      connectingText.value = '正在打洞直连 / 协商传输通道...';
    } else if (st === 'connected') {
      clearDisconnectedGraceTimer();
      if (videoEl.value && videoEl.value.readyState >= 2) {
        markFrameReady();
      } else {
        scheduleFrameReadyFallback();
      }
    } else if (st === 'disconnected') {
      toast('网络波动，正在尝试恢复...');
      if (!disconnectedGraceTimer) {
        disconnectedGraceTimer = setTimeout(() => {
          disconnectedGraceTimer = null;
          toast('连接已中断');
          disconnect();
        }, 10000);
      }
    }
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
    let resUpdated = false;
    if (typeof info.width === 'number' && info.width > 0 && info.width !== hostResW) {
      hostResW = info.width;
      resUpdated = true;
    }
    if (typeof info.height === 'number' && info.height > 0 && info.height !== hostResH) {
      hostResH = info.height;
      resUpdated = true;
    }
    if (resUpdated) {
      touchCtrl?.syncCursorPosition();
    }
    if (typeof info.hevcSupported === 'boolean') hevcSupported.value = info.hevcSupported;
    if (typeof info.actualKbps === 'number') actualKbps.value = info.actualKbps;
    if (typeof info.audioAvailable === 'boolean') audioAvailable.value = info.audioAvailable;
    if (typeof info.privacyEnabled === 'boolean') privacyEnabled.value = info.privacyEnabled;
    if (info.privacyMode === 'black' || info.privacyMode === 'brand' || info.privacyMode === 'image') {
      privacyMode.value = info.privacyMode;
    }
    if (info.privacyFit === 'cover' || info.privacyFit === 'contain' || info.privacyFit === 'center') {
      privacyFit.value = info.privacyFit;
    }
    if (typeof info.privacyHasImage === 'boolean') privacyHasImage.value = info.privacyHasImage;
    if (typeof info.virtualDisplay === 'boolean') virtualDisplay.value = info.virtualDisplay;
    if (typeof info.screenLocked === 'boolean') screenLocked.value = info.screenLocked;
    if (typeof info.unlockConfigured === 'boolean') unlockConfigured.value = info.unlockConfigured;
    if (typeof info.autoUnlock === 'boolean') autoUnlockEnabled.value = info.autoUnlock;
    if (typeof info.secureDesktopOK === 'boolean') secureDesktopOK.value = info.secureDesktopOK;
    if (typeof info.gamepadAvailable === 'boolean') physPadAvail.value = info.gamepadAvailable;
    if (typeof info.monitorIndex === 'number') monitorIndex.value = info.monitorIndex;
    if (typeof info.scaleHeight === 'number') scaleHeight.value = info.scaleHeight;
    if (Array.isArray(info.monitors)) {
      monitors.value = info.monitors as typeof monitors.value;
    }
  };
  props.client.h.onUnlockResult = (res: { ok: boolean; message: string }) => {
    unlockBusy.value = false;
    toast(res.message || (res.ok ? '操作成功' : '解锁失败'));
  };
  props.client.h.onCursor = (shape?: string, normX?: number, normY?: number) => {
    const hasShape = typeof shape === 'string' && shape.length > 0;
    if (hasShape && videoEl.value) videoEl.value.style.cursor = shape;
    touchCtrl?.applyRemoteCursor(shape, normX, normY);
    if (hasShape && !isTouch) {
      cursorVisible.value = pointerLocked.value && shape !== 'none';
      cursorShape.value = shape || 'default';
    }
  };
  props.client.h.onClipboardData = async (text: string, auto: boolean) => {
    if (!text) return;
    if (auto && !state.prefs.autoClip) return;
    lastClipText = text;
    const ok = await copyToClipboard(text);
    if (ok) {
      if (!auto) toast('已同步远端剪贴板');
    } else {
      pendingClipText = text;
      if (!auto) toast('剪贴板权限受限，点击画面后重试');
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
  startConnectTimeout();
});

onBeforeUnmount(() => {
  if (connectingFallbackTimer) {
    clearTimeout(connectingFallbackTimer);
    connectingFallbackTimer = null;
  }
  clearConnectTimeoutTimer();
  clearDisconnectedGraceTimer();
  if (gestureHintTimer) {
    clearTimeout(gestureHintTimer);
    gestureHintTimer = null;
  }
  document.removeEventListener('pointerlockchange', handlePointerLockChange);
  window.removeEventListener('resize', onWindowResize);
  window.visualViewport?.removeEventListener('resize', onWindowResize);
  window.visualViewport?.removeEventListener('scroll', updateWebImeOffset);
  window.__plumeOnBackPressed = undefined;
  window.__plumeOnImeHeight = undefined;
  hideAndroidSoftKeyboard();
  offHotkey?.();
  offHotkey = null;
  offForeground?.();
  offForeground = null;
  void setGlobalHotkeyHook(false);
  setRemoteMobileMode(false);
  pcInput?.destroy();
  touchCtrl?.destroy();
  physGamepad?.destroy();
  padManager?.destroy();
  padManager = null;
  fileClient?.detachChannel();
  props.client.h.onCtrlOpen = undefined;
  props.client.h.onTrack = undefined;
  props.client.h.onRTCState = undefined;
  props.client.h.onStats = undefined;
  props.client.h.onHostInfo = undefined;
  props.client.h.onUnlockResult = undefined;
  props.client.h.onCursor = undefined;
  props.client.h.onClipboardData = undefined;
  props.client.h.onFileChannel = undefined;
  props.client.h.onCodecFallback = undefined;
  props.client.stopSession(true);
  if (videoEl.value) {
    videoEl.value.srcObject = null;
  }
  if (document.pointerLockElement) {
    document.exitPointerLock();
  }
  if (pendingClipText) pendingClipText = '';
});
</script>

<template>
  <div
    class="remote-root"
    @click="retryPendingClipboard"
    @dragenter.prevent="onDragEnter"
    @dragover.prevent
    @dragleave="onDragLeave"
    @drop="onDropFile"
  >
    <!-- Fullscreen touch capture stage with transformable video layer -->
    <div ref="touchStageEl" class="touch-stage">
      <div class="video-transform" :style="videoTransformStyle">
        <video
          ref="videoEl"
          class="remote-video"
          :poster="PRECONNECT_POSTER_URL"
          autoplay
          playsinline
          :muted="audioMuted"
          @loadeddata="markFrameReady"
          @playing="markFrameReady"
        ></video>
      </div>
    </div>

    <!-- High-contrast SVG virtual cursor (tip anchored at 0,0) -->
    <div
      ref="cursorEl"
      class="virtual-cursor"
      :class="{
        hidden: !cursorVisible,
        dragging: dragLocked || cursorDragging,
        'cursor-text': cursorShape === 'text',
        'cursor-pointer': cursorShape === 'pointer',
        'cursor-none': cursorShape === 'none' && !dragLocked && !virtualMouseOpen,
      }"
    >
      <svg class="cursor-arrow" width="24" height="24" viewBox="0 0 24 24" fill="none">
        <path
          d="M2 2L2 19.5L6.6 15.2L9.8 22L12.5 20.7L9.3 14.1L15.5 14.1L2 2Z"
          fill="#f4f4f5"
          stroke="#09090b"
          stroke-width="1.8"
          stroke-linejoin="round"
        />
      </svg>
      <span class="cursor-caret"></span>
      <span class="cursor-ring"></span>
    </div>

    <!-- Click visual feedback ripples -->
    <div
      v-for="rp in ripples"
      :key="rp.id"
      class="click-ripple"
      :class="rp.kind"
      :style="{ left: `${rp.x}px`, top: `${rp.y}px` }"
    ></div>

    <!-- Virtual Gamepad Overlay -->
    <div ref="padOverlayEl" class="gamepad-overlay" :class="{ hidden: !gamepadOn, editing: padEditing }"></div>

    <!-- Compact Top Editor Bar -->
    <div v-if="padEditing" class="pad-editor-bar" @touchstart.stop @click.stop>
      <select :value="padState.activeProfileId" class="select pad-prof-sel" @change="onPadProfileChange">
        <option v-for="p in padState.profiles" :key="p.id" :value="p.id">{{ p.name }}</option>
      </select>
      <button type="button" class="btn ghost sm" @click="onPadNewProfile">新建</button>
      <button type="button" class="btn ghost sm" @click="padManager?.deleteProfile()">删方案</button>
      <button type="button" class="btn ghost sm" @click="padManager?.resetProfiles()">重置</button>
      <button type="button" class="btn secondary sm" @click="padAddModalOpen = true">+ 新增</button>
      <label class="pad-sens-ctrl" title="控制右半屏空白区域滑动转视角的开关与灵敏度倍率">
        <input
          type="checkbox"
          :checked="padState.camEnabled"
          @change="padManager?.setCamEnabled(($event.target as HTMLInputElement).checked)"
        />
        <span>灵敏度</span>
        <input
          type="range"
          min="0.5"
          max="3"
          step="0.1"
          :disabled="!padState.camEnabled"
          :value="padState.camSens"
          style="width:58px;"
          @input="padManager?.setCamSens(Number(($event.target as HTMLInputElement).value))"
        />
        <span class="mono pad-sens-val">{{ padState.camSens.toFixed(1) }}×</span>
      </label>
      <button type="button" class="btn primary sm" @click="onPadEditDone">完成</button>
    </div>

    <!-- Bottom Contextual Property Bar for Selected Control -->
    <div v-if="padEditing" class="pad-inspector-bar" @touchstart.stop @click.stop>
      <span class="mono pad-insp-name">{{ padState.selected ? padState.selected.label : '点选控件调整' }}</span>
      <div class="pad-shape-group" title="按钮形状">
        <button
          v-for="s in PAD_SHAPES"
          :key="s.value"
          type="button"
          class="pad-shape-opt"
          :class="{ active: padState.selected?.shape === s.value }"
          :title="s.title"
          :disabled="!padState.selected || padState.selected.kind === 'joystick'"
          @click="padManager?.updateSelectedItem({ shape: s.value })"
        >
          <span class="pad-shape-glyph" :class="`g-${s.value}`"></span>
        </button>
      </div>
      <label class="pad-insp-slider">
        缩放
        <input
          type="range"
          min="0.6"
          max="1.8"
          step="0.05"
          :disabled="!padState.selected"
          :value="padState.selected?.scale ?? 1"
          style="width:58px;"
          @input="padManager?.updateSelectedItem({ scale: Number(($event.target as HTMLInputElement).value) })"
        />
      </label>
      <label class="pad-insp-slider">
        透明
        <input
          type="range"
          min="0.2"
          max="1"
          step="0.05"
          :disabled="!padState.selected"
          :value="padState.selected?.opacity ?? 0.85"
          style="width:58px;"
          @input="padManager?.updateSelectedItem({ opacity: Number(($event.target as HTMLInputElement).value) })"
        />
      </label>
      <button type="button" class="btn ghost sm" :disabled="!padState.selected" @click="padManager?.deleteSelectedItem()">删除</button>
    </div>

    <!-- Visual Add Button Modal -->
    <div
      v-if="padAddModalOpen"
      class="modal-backdrop"
      style="z-index:72;"
      @touchstart.stop
      @click.self="padAddModalOpen = false"
    >
      <div class="modal mech-box pad-add-modal" @click.stop>
        <div class="modal-head">
          <b class="mono">GAMEPAD // 新增按钮</b>
          <button class="icon-btn" type="button" @click="padAddModalOpen = false"><X :size="15" /></button>
        </div>

        <div class="pad-add-sec">
          <div class="pad-add-lbl">1. 按钮类型</div>
          <div class="chip-group">
            <button type="button" class="chip" :class="{ active: padAddKind === 'key' }" @click="padAddKind = 'key'">单键</button>
            <button type="button" class="chip" :class="{ active: padAddKind === 'mouse' }" @click="padAddKind = 'mouse'">鼠标键</button>
            <button type="button" class="chip" :class="{ active: padAddKind === 'macro' }" @click="padAddKind = 'macro'">组合键</button>
          </div>
        </div>

        <div v-if="padAddKind === 'key'" class="pad-add-sec pad-key-scroll">
          <div class="pad-add-lbl">2. 选择按键（自动生成标准键码）</div>
          <div v-for="grp in PAD_KEY_GROUPS" :key="grp.title" style="margin-bottom:8px;">
            <div class="pad-grp-title">{{ grp.title }}</div>
            <div class="pad-key-grid">
              <button
                v-for="[lbl, code] in grp.keys"
                :key="code"
                type="button"
                class="pad-pick-key mono"
                :class="{ active: padAddSingleCode === code }"
                @click="padAddSingleCode = code; padAddSingleLabel = lbl"
              >
                {{ lbl }}
              </button>
            </div>
          </div>
        </div>

        <div v-else-if="padAddKind === 'mouse'" class="pad-add-sec">
          <div class="pad-add-lbl">2. 选择鼠标按键</div>
          <div class="pad-key-grid">
            <button type="button" class="pad-pick-key" :class="{ active: padAddMouseBtn === 0 }" @click="padAddMouseBtn = 0; padAddMouseLabel = 'LMB'">左键 (LMB)</button>
            <button type="button" class="pad-pick-key" :class="{ active: padAddMouseBtn === 2 }" @click="padAddMouseBtn = 2; padAddMouseLabel = 'RMB'">右键 (RMB)</button>
            <button type="button" class="pad-pick-key" :class="{ active: padAddMouseBtn === 1 }" @click="padAddMouseBtn = 1; padAddMouseLabel = 'MMB'">中键 (MMB)</button>
          </div>
        </div>

        <div v-else class="pad-add-sec pad-key-scroll">
          <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px;">
            <span class="pad-add-lbl" style="margin:0;">2. 自由组合任意按键（最多 6 键，如 A+D）</span>
            <button type="button" class="btn ghost sm" @click="padAddMacroSeq = []">清空</button>
          </div>
          <div class="pad-combo-seq">
            <span v-if="padAddMacroSeq.length === 0" style="font-size:11px;color:var(--ink-3);">请点击下方按键加入组合序列</span>
            <span v-for="code in padAddMacroSeq" :key="code" class="pad-combo-pill mono" @click="onPadToggleMacroKey(code)">
              {{ keyCodeToLabel(code) }} ×
            </span>
          </div>
          <div class="pad-key-grid" style="margin-bottom:8px;">
            <button
              v-for="pre in PAD_MACRO_PRESETS"
              :key="pre.label"
              type="button"
              class="pad-pick-key mono"
              @click="onPadApplyMacroPreset(pre)"
            >
              {{ pre.label }}
            </button>
          </div>
          <div v-for="grp in COMBO_KEY_GROUPS_WITH_MOUSE" :key="grp.title" style="margin-bottom:7px;">
            <div class="pad-grp-title">{{ grp.title }}</div>
            <div class="pad-key-grid">
              <button
                v-for="[lbl, code] in grp.keys"
                :key="code"
                type="button"
                class="pad-pick-key mono"
                :class="{ active: padAddMacroSeq.includes(code) }"
                @click="onPadToggleMacroKey(code)"
              >
                {{ lbl }}
              </button>
            </div>
          </div>
          <div class="pad-grp-title" style="margin-top:6px;">触发模式</div>
          <div class="chip-group">
            <button type="button" class="chip" :class="{ active: padAddMacroTrigger === 'hold' }" @click="padAddMacroTrigger = 'hold'">按住联动（游戏）</button>
            <button type="button" class="chip" :class="{ active: padAddMacroTrigger === 'tap' }" @click="padAddMacroTrigger = 'tap'">一键点按（快捷键）</button>
          </div>
        </div>

        <div class="pad-add-sec">
          <div class="pad-add-lbl">3. 按钮形状</div>
          <div class="pad-key-grid">
            <button
              v-for="s in PAD_SHAPES"
              :key="s.value"
              type="button"
              class="pad-pick-key"
              :class="{ active: padAddShape === s.value }"
              @click="padAddShape = s.value"
            >
              {{ s.title }}
            </button>
          </div>
        </div>

        <div class="pad-add-sec">
          <div class="pad-add-lbl">4. 显示标签（可选，留空自动使用键名）</div>
          <input v-model="padAddCustomLabel" class="input" maxlength="16" placeholder="例如：冲刺 / 互动 / 复制" />
        </div>

        <div class="pad-add-preview mono">
          <span>显示：<b>{{ padAddPreviewLabel }}</b></span>
          <span>键码：<b>{{ padAddPreviewCode }}</b></span>
        </div>

        <div style="display:flex;gap:8px;justify-content:flex-end;">
          <button type="button" class="btn ghost sm" @click="padAddModalOpen = false">取消</button>
          <button type="button" class="btn primary sm" @click="onPadConfirmAdd">添加到画布</button>
        </div>
      </div>
    </div>

    <div v-if="dropActive" class="drop-overlay" style="pointer-events:none;">
      <div class="drop-box mono">DROP // 松手上传文件至远端电脑</div>
    </div>

    <div v-if="connecting" class="connecting-overlay cad-reticle-bg">
      <div class="cad-reticle">
        <span class="cr cr-tl"></span>
        <span class="cr cr-tr"></span>
        <span class="cr cr-bl"></span>
        <span class="cr cr-br"></span>
        <svg width="58" height="58" viewBox="0 0 64 64" fill="none">
          <polygon points="16,14 44,14 34,32 50,32 40,50 14,50 24,32" stroke="#F4F4F5" stroke-width="2.8" stroke-linejoin="miter" />
          <circle cx="32" cy="32" r="2.7" fill="#F4F4F5" />
        </svg>
      </div>
      <div style="text-align:center;">
        <div class="mono" style="font-size:12px;letter-spacing:0.22em;color:#f4f4f5;margin-bottom:4px;">PLUMEDESK</div>
        <div class="mono" style="font-size:11px;letter-spacing:0.1em;color:#a1a1aa;">{{ connectingText }}</div>
      </div>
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
        <button class="tb-tool" @click="triggerSAS"><Keyboard :size="13" /> CAD</button>
        <button class="tb-tool" @click="drawerOpen = true">更多设置</button>
        <button class="tb-tool" @click="toggleFullscreen"><Maximize2 :size="13" /></button>
        <span class="tb-sep"></span>
        <button class="tb-tool" style="border-color:rgba(255,255,255,0.3);color:#fff;" @click="disconnect">断开</button>
      </div>
    </div>

    <!-- Mobile UU-style Floating Action Dock -->
    <template v-else>
      <div
        class="m-dock"
        :style="{ top: `${dockTopPct}%` }"
        @touchstart.stop
        @touchmove.stop
        @touchend.stop
        @click.stop
      >
        <button
          type="button"
          class="m-dock-grip mono"
          @touchstart.stop="onDockDragStart"
          @touchmove.stop.prevent="onDockDragMove"
          @touchend.stop="onDockDragEnd"
          @click="dockExpanded = !dockExpanded"
        >
          {{ dockExpanded ? '◀' : '▶' }}
        </button>

        <template v-if="dockExpanded">
          <button
            v-for="id in dockPinnedIds"
            :key="id"
            type="button"
            class="m-dock-btn"
            :class="{ active: isDockActionActive(id) }"
            @click="triggerDockAction(id)"
          >
            <Keyboard v-if="id === 'keyboard'" :size="15" />
            <Mouse v-else-if="id === 'mouse'" :size="15" />
            <MousePointer2 v-else-if="id === 'touchMode'" :size="15" />
            <Hand v-else-if="id === 'pan'" :size="15" />
            <Gamepad2 v-else-if="id === 'gamepad'" :size="15" />
            <SlidersHorizontal v-else-if="id === 'padEdit'" :size="15" />
            <Smartphone v-else-if="id === 'orientation'" :size="15" />
            <RotateCcw v-else-if="id === 'reset'" :size="15" />
            <FolderOpen v-else-if="id === 'files'" :size="15" />
            <Settings2 v-else-if="id === 'drawer'" :size="15" />
            <VolumeX v-else-if="id === 'mute' && audioMuted" :size="15" />
            <Volume2 v-else-if="id === 'mute'" :size="15" />
            <Clipboard v-else-if="id === 'clip'" :size="15" />
            <Monitor v-else-if="id === 'pcKb'" :size="15" />
            <Shield v-else-if="id === 'privacy'" :size="15" />
            <Zap v-else-if="id === 'cad'" :size="15" />
            <span>{{ getDockShortLabel(id) }}</span>
          </button>
          <button
            type="button"
            class="m-dock-btn m-dock-more"
            :class="{ active: moreMenuOpen }"
            @click="moreMenuOpen = !moreMenuOpen"
          >
            <MoreHorizontal :size="15" />
            <span>更多</span>
          </button>
        </template>
      </div>

      <!-- Mobile More Menu Popover -->
      <div
        v-if="moreMenuOpen"
        class="float-menu"
        :style="{ top: `${dockTopPct}%` }"
        @touchstart.stop
        @touchmove.stop
        @touchend.stop
        @click.stop
      >
        <button
          v-for="id in dockMoreIds"
          :key="id"
          class="fm-item"
          :class="{ active: isDockActionActive(id) }"
          @click="triggerDockAction(id, true)"
        >
          {{ getDockMenuLabel(id) }}
        </button>
        <button class="fm-item" @click="dockEditorOpen = true; moreMenuOpen = false">自定义栏</button>
        <button class="fm-item danger" @click="disconnect">断开连接</button>
      </div>

      <!-- Custom Quick Dock Editor Modal -->
      <div
        v-if="dockEditorOpen"
        class="modal-backdrop"
        style="z-index:74;"
        @touchstart.stop
        @click.self="dockEditorOpen = false"
      >
        <div class="modal mech-box pad-add-modal" @click.stop>
          <div class="modal-head">
            <b class="mono">DOCK // 自定义快捷栏 ({{ dockPinnedIds.length }}/{{ MAX_DOCK_PINNED }})</b>
            <button class="icon-btn" type="button" @click="dockEditorOpen = false"><X :size="15" /></button>
          </div>
          <p class="desc" style="margin-bottom:10px;">
            勾选的项目将显示在「更多」按钮上方（最多 {{ MAX_DOCK_PINNED }} 项），其余自动收纳至「更多」菜单。
          </p>
          <div class="dock-cfg-list">
            <div v-for="item in dockOrderedConfig" :key="item.id" class="dock-cfg-row">
              <div style="display:flex;align-items:center;gap:8px;min-width:0;">
                <span style="font-size:12.5px;font-weight:600;">{{ item.label }}</span>
                <span class="tag mono" :class="item.pinned ? 'solid' : ''">{{ item.pinned ? '快捷栏' : '更多内' }}</span>
              </div>
              <div style="display:flex;align-items:center;gap:5px;">
                <button v-if="item.pinned" class="btn ghost sm" type="button" @click="moveDockPin(item.id, -1)">↑</button>
                <button v-if="item.pinned" class="btn ghost sm" type="button" @click="moveDockPin(item.id, 1)">↓</button>
                <label class="switch">
                  <input type="checkbox" :checked="item.pinned" @change="toggleDockPin(item.id)" />
                  <span class="slider"></span>
                </label>
              </div>
            </div>
          </div>
          <div style="display:flex;justify-content:space-between;margin-top:12px;">
            <button class="btn ghost sm" type="button" @click="resetDockPins">恢复默认</button>
            <button class="btn primary sm" type="button" @click="dockEditorOpen = false">完成</button>
          </div>
        </div>
      </div>

      <!-- Viewport reset chip when zoomed or panned -->
      <button
        v-if="vpZoom > 1.02 || Math.abs(vpPanX) > 4 || Math.abs(vpPanY) > 4"
        type="button"
        class="vp-reset-chip mono"
        @touchstart.stop
        @click.stop="onResetViewport"
      >
        <RotateCcw :size="11" />
        <span>{{ vpZoom.toFixed(1) }}× 复位</span>
      </button>

      <!-- One-time gesture hint bar -->
      <div
        v-if="gestureHintVisible && !connecting && !keyboardOpen"
        class="gesture-hint mono"
        @click.stop="gestureHintVisible = false"
      >
        滑屏移鼠标 · 轻点左键 · 双击左键 · 双指轻点右键 · 双指滚轮/缩放
      </div>
    </template>

    <!-- Draggable Floating Virtual Mouse -->
    <VirtualMousePad
      v-if="virtualMouseOpen"
      :drag-locked="dragLocked"
      @close="closeVirtualMouse"
      @move-delta="(d) => touchCtrl?.moveCursorByDelta(d.dx, d.dy, 1)"
      @wheel="(w) => props.client.sendMouseWheel(w.dx, w.dy)"
      @mouse-btn="(b) => touchCtrl?.sendMouseBtnAtCursor(b.button, b.down)"
      @left-click="() => touchCtrl?.sendLeftClick()"
      @double-click="() => touchCtrl?.sendDoubleClick()"
      @right-click="() => touchCtrl?.sendRightClick()"
      @toggle-drag-lock="toggleDragLock"
    />

    <!-- Lock Screen Floating Bar (positioned at top so Windows password box stays clear) -->
    <div
      v-if="screenLocked && !connecting"
      class="lock-bar mono"
      @touchstart.stop
      @touchmove.stop
      @touchend.stop
      @click.stop
    >
      <span class="lock-title"><Lock :size="12" /> 已锁屏</span>
      <template v-if="secureDesktopOK">
        <button
          v-if="unlockConfigured"
          type="button"
          class="lock-btn primary"
          :disabled="unlockBusy"
          @click="triggerQuickUnlock"
        >
          <Unlock :size="11" /> {{ unlockBusy ? '解锁中...' : '一键解锁' }}
        </button>
        <button type="button" class="lock-btn" @click="openUnlockModal('unlock')">输入密码</button>
        <button type="button" class="lock-btn" @click="triggerSAS">CAD</button>
      </template>
      <span v-else class="lock-warn">需开启无人值守服务</span>
    </div>

    <!-- Unlock / Save Credential Modal (local DPAPI encryption on host only) -->
    <div
      v-if="unlockModalOpen"
      class="modal-backdrop"
      style="z-index:70;"
      @touchstart.stop
      @click.self="unlockModalOpen = false"
    >
      <div class="modal mech-box" @click.stop>
        <div class="modal-head">
          <b class="mono">{{ unlockConfigMode === 'save' ? 'UNLOCK // SAVE' : 'UNLOCK // REMOTE' }}</b>
          <button class="icon-btn" type="button" @click="unlockModalOpen = false">×</button>
        </div>
        <p class="desc" style="margin-bottom:10px;">
          密码仅直传至被控端，使用 Windows DPAPI 本地加密保存，绝不经过服务器、不回传客户端、不写入日志或剪贴板。
        </p>
        <form @submit.prevent="submitUnlockModal">
          <div class="field">
            <label>Windows 登录密码 / PIN</label>
            <input
              v-model="unlockPasswordInput"
              class="input mono"
              type="password"
              autocomplete="off"
              placeholder="输入解锁密码或 PIN"
              required
            />
          </div>
          <label v-if="unlockConfigMode === 'unlock'" class="setting-row" style="padding:4px 0 8px;">
            <span style="font-size:12px;">加密保存于被控端（供下次一键/自动解锁）</span>
            <label class="switch"><input v-model="unlockSaveCred" type="checkbox" /><span class="slider"></span></label>
          </label>
          <label v-if="unlockConfigMode === 'save' || unlockSaveCred" class="setting-row" style="padding:4px 0 10px;">
            <span style="font-size:12px;">下次连接锁屏时自动解锁</span>
            <label class="switch"><input v-model="unlockAutoAfterSave" type="checkbox" /><span class="slider"></span></label>
          </label>
          <div style="display:flex;gap:8px;justify-content:flex-end;">
            <button class="btn ghost" type="button" @click="unlockModalOpen = false">取消</button>
            <button class="btn primary" type="submit" :disabled="unlockBusy">
              {{ unlockConfigMode === 'save' ? '加密保存' : '立即解锁' }}
            </button>
          </div>
        </form>
      </div>
    </div>

    <!-- Bottom Dual-Mode Keyboard Panel -->
    <MobileKeyboardPanel
      v-if="keyboardOpen"
      ref="keyboardRef"
      :pan-mode="panMode"
      :zoom="vpZoom"
      :initial-mode="keyboardMode"
      :ime-offset-px="imeOffsetPx"
      @close="closeKeyboard"
      @mode-change="onKeyboardModeChange"
      @key="sendKeyEvent"
      @combo="sendCombo"
      @type-text="sendTextRaw"
      @toggle-pan="togglePanMode"
      @zoom-step="onZoomStep"
      @reset-viewport="onResetViewport"
    />

    <!-- Draggable & Collapsible Perf HUD -->
    <div
      ref="hudEl"
      class="perf-hud mono"
      :class="{ collapsed: hudCollapsed }"
      :style="hudStyle"
      @pointerdown.stop="onHudPointerDown"
      @pointermove.stop="onHudPointerMove"
      @pointerup.stop="onHudPointerUp"
      @pointercancel.stop="onHudPointerUp"
      @touchstart.stop
      @touchmove.stop
      @touchend.stop
    >
      <div class="hud-body" @click.stop="onHudBodyClick">
        <span class="hud-dot" :class="health"></span>
        <template v-if="hudCollapsed">
          <span>{{ rtt }}MS</span>
        </template>
        <template v-else>
          <span>{{ pathType }}</span>
          <span>{{ rtt }}MS</span>
          <span>{{ fps }}FPS</span>
          <span>{{ mbps }}M</span>
          <span>{{ lossPct }}%</span>
        </template>
      </div>
      <button
        type="button"
        class="hud-fold-btn"
        :title="hudCollapsed ? '展开状态栏' : '折叠状态栏'"
        @pointerdown.stop
        @mousedown.stop
        @touchstart.stop
        @click.stop="toggleHudCollapsed($event)"
      >
        <ChevronLeft v-if="hudCollapsed" :size="12" />
        <ChevronRight v-else :size="12" />
      </button>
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
        <button class="btn secondary sm" :disabled="!fileParentPath" @click="openFileDir(fileParentPath)">上一级</button>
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
          <div style="display:flex;justify-content:space-between;align-items:center;gap:6px;font-size:10.5px;">
            <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;flex:1;">{{ t.dir === 'up' ? '↑' : '↓' }} {{ t.name }}</span>
            <span>{{ t.status === 'done' ? 'OK' : t.status === 'error' ? 'ERR' : `${Math.round((t.done / Math.max(1, t.total)) * 100)}%` }}</span>
            <button v-if="t.status === 'active'" class="icon-btn" type="button" title="取消" style="padding:0 4px;" @click="fileClient?.cancel(t.id)">×</button>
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
          <div style="font-size:10.5px;color:var(--ink-3);margin-top:-4px;margin-bottom:6px;line-height:1.4;">
            开启后重连自动保持；断开连接时远端将自动锁屏。
          </div>
          <div class="chip-group" style="margin-bottom:6px;">
            <button type="button" class="chip" :class="{ active: privacyMode === 'black' }" style="padding:3px 7px;font-size:10.5px;" @click="setRemotePrivacyMode('black')">默认黑屏</button>
            <button type="button" class="chip" :class="{ active: privacyMode === 'brand' }" style="padding:3px 7px;font-size:10.5px;" @click="setRemotePrivacyMode('brand')">官方图</button>
            <button type="button" class="chip" :class="{ active: privacyMode === 'image' }" :disabled="!privacyHasImage" style="padding:3px 7px;font-size:10.5px;" @click="setRemotePrivacyMode('image')">自定义图</button>
          </div>
          <div style="display:flex;gap:5px;flex-wrap:wrap;align-items:center;margin-bottom:6px;">
            <label class="btn secondary sm" style="cursor:pointer;padding:3px 8px;font-size:10.5px;">
              {{ privacyImgBusy ? '上传中...' : '上传隐私图片' }}
              <input type="file" accept="image/*" hidden :disabled="privacyImgBusy" @change="onUploadRemotePrivacyImage" />
            </label>
            <button v-if="privacyHasImage" class="btn ghost sm" type="button" style="padding:3px 8px;font-size:10.5px;" @click="clearRemotePrivacyImage">清除</button>
            <select
              v-if="privacyMode === 'image'"
              :value="privacyFit"
              class="select"
              style="width:94px;padding:3px 6px;font-size:10.5px;"
              @change="setRemotePrivacyFit(($event.target as HTMLSelectElement).value as 'cover' | 'contain' | 'center')"
            >
              <option value="cover">铺满</option>
              <option value="contain">适应</option>
              <option value="center">居中</option>
            </select>
          </div>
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
          <div class="d-lbl mono">SHORTCUTS</div>
          <div class="chip-group">
            <button v-for="c in ['Escape','Tab','MetaLeft+KeyD','AltLeft+Tab','ControlLeft+KeyC','ControlLeft+KeyV','ControlLeft+AltLeft+Delete']" :key="c" class="chip mono" style="font-size:10px;padding:3px 7px;" @click="sendCombo(c)">
              {{ c.replace(/Left/g,'').replace(/Key/g,'') }}
            </button>
          </div>
        </div>

        <div class="d-sec">
          <div class="d-lbl mono">POWER &amp; UNLOCK</div>
          <div
            v-if="!secureDesktopOK"
            class="mono"
            style="font-size:10.5px;color:#fbbf24;background:rgba(251,191,36,0.08);border:1px solid rgba(251,191,36,0.3);padding:6px 8px;margin-bottom:8px;line-height:1.45;"
          >
            当前为普通用户模式，锁屏解锁/任务管理器/UAC 控制需在电脑端开启「无人值守服务」。
          </div>
          <div class="setting-row">
            <span>锁屏自动解锁（本地 DPAPI）</span>
            <label class="switch"><input :checked="autoUnlockEnabled" type="checkbox" @change="toggleAutoUnlockPref" /><span class="slider"></span></label>
          </div>
          <div style="display:flex;gap:6px;margin-bottom:8px;">
            <button class="btn secondary sm full" @click="openUnlockModal('save')">
              {{ unlockConfigured ? '更新解锁密码' : '设置解锁密码' }}
            </button>
            <button v-if="unlockConfigured" class="btn ghost sm" @click="clearSavedUnlockCred">清除</button>
          </div>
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
.touch-stage { position: absolute; inset: 0; overflow: hidden; touch-action: none; }
.video-transform { width: 100%; height: 100%; transform-origin: center center; }
.remote-video { width: 100%; height: 100%; object-fit: contain; display: block; pointer-events: auto; }
.drop-overlay, .connecting-overlay {
  position: absolute; inset: 0; background: rgba(9, 9, 11, 0.94); color: #f4f4f5;
  display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 16px; z-index: 40;
}
.cad-reticle-bg {
  background:
    radial-gradient(circle at 50% 48%, rgba(244, 244, 245, 0.065) 0%, rgba(9, 9, 11, 0) 56%),
    linear-gradient(to right, rgba(255, 255, 255, 0.035) 1px, transparent 1px),
    linear-gradient(to bottom, rgba(255, 255, 255, 0.035) 1px, transparent 1px),
    #09090b;
  background-size: 100% 100%, 28px 28px, 28px 28px, 100% 100%;
}
.cad-reticle {
  position: relative; width: 108px; height: 108px;
  display: grid; place-items: center;
}
.cad-reticle::before, .cad-reticle::after {
  content: ""; position: absolute; inset: 0; border-radius: 50%;
  border: 1px solid rgba(244, 244, 245, 0.16);
  animation: cad-pulse-ring 2.4s ease-out infinite;
}
.cad-reticle::after { animation-delay: 1.2s; }
.cad-reticle .cr { position: absolute; width: 10px; height: 10px; border-color: rgba(244, 244, 245, 0.5); border-style: solid; }
.cad-reticle .cr-tl { top: -8px; left: -8px; border-width: 1.5px 0 0 1.5px; }
.cad-reticle .cr-tr { top: -8px; right: -8px; border-width: 1.5px 1.5px 0 0; }
.cad-reticle .cr-bl { bottom: -8px; left: -8px; border-width: 0 0 1.5px 1.5px; }
.cad-reticle .cr-br { bottom: -8px; right: -8px; border-width: 0 1.5px 1.5px 0; }
@keyframes cad-pulse-ring {
  0% { transform: scale(0.88); opacity: 0.7; }
  100% { transform: scale(1.48); opacity: 0; }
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
  position: fixed; top: 8px; right: 8px; z-index: 28;
  background: rgba(9, 9, 11, 0.90);
  color: #f4f4f5; border: 1px solid rgba(255, 255, 255, 0.24);
  border-radius: 3px; padding: 3px 4px 3px 8px;
  display: inline-flex; align-items: center; gap: 6px; font-size: 10px;
  cursor: grab; touch-action: none; user-select: none;
}
.perf-hud:active { cursor: grabbing; }
.perf-hud.collapsed { padding: 3px 4px 3px 6px; gap: 4px; opacity: 0.85; }
.hud-body { display: inline-flex; align-items: center; gap: 7px; cursor: pointer; }
.hud-dot { width: 6px; height: 6px; border-radius: 50%; background: #4ade80; flex-shrink: 0; }
.hud-dot.warn { background: #fbbf24; }
.hud-dot.bad { background: #f87171; }
.hud-fold-btn {
  display: inline-flex; align-items: center; justify-content: center;
  width: 20px; height: 20px; border-radius: 2px;
  color: #d4d4d8; background: rgba(255, 255, 255, 0.08);
}
.hud-fold-btn:hover { background: rgba(255, 255, 255, 0.18); color: #fff; }
.hud-fold-btn svg { pointer-events: none; }

.lock-bar {
  position: fixed; top: 38px; left: 50%; transform: translateX(-50%); z-index: 33;
  display: inline-flex; align-items: center; gap: 6px;
  background: rgba(9, 9, 11, 0.94);
  border: 1px solid rgba(255, 255, 255, 0.3); border-radius: 3px;
  padding: 5px 10px; color: #f4f4f5; font-size: 11px; white-space: nowrap;
  max-width: 94vw; overflow-x: auto;
}
.lock-title { display: inline-flex; align-items: center; gap: 4px; font-weight: 700; }
.lock-btn {
  display: inline-flex; align-items: center; gap: 3px;
  padding: 3px 8px; border: 1px solid rgba(255, 255, 255, 0.25);
  border-radius: 2px; font-size: 10.5px; color: #f4f4f5; background: rgba(255, 255, 255, 0.06);
}
.lock-btn.primary { background: #f4f4f5; color: #09090b; border-color: #f4f4f5; font-weight: 700; }
.lock-warn { color: #fbbf24; font-size: 10.5px; }

/* Mobile UU-style vertical floating dock */
.m-dock {
  position: fixed;
  left: 6px;
  transform: translateY(-50%);
  z-index: 32;
  display: flex;
  flex-direction: column;
  align-items: stretch;
  gap: 2px;
  background: rgba(12, 12, 15, 0.92);
  border: 1px solid rgba(255, 255, 255, 0.26);
  border-radius: 4px;
  padding: 3px;
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.5);
  touch-action: none;
}
.m-dock-grip {
  height: 22px;
  border-radius: 2px;
  font-size: 10px;
  color: #d4d4d8;
  background: rgba(255, 255, 255, 0.08);
  display: grid;
  place-items: center;
}
.m-dock-btn {
  width: 44px;
  height: 40px;
  border-radius: 2px;
  color: #e4e4e7;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 2px;
  font-size: 9.5px;
  font-weight: 600;
  border: 1px solid transparent;
}
.m-dock-btn.active {
  background: #f4f4f5;
  color: #09090b;
  border-color: #f4f4f5;
}
.m-dock-more {
  border-top: 1px solid rgba(255, 255, 255, 0.14);
  margin-top: 2px;
}
.dock-cfg-list {
  max-height: 280px;
  overflow-y: auto;
  border: 1px solid var(--line);
  background: var(--bg-0);
}
.dock-cfg-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-bottom: 1px solid var(--line);
}
.dock-cfg-row:last-child { border-bottom: none; }
.pad-combo-seq {
  min-height: 30px;
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  align-items: center;
  padding: 4px 6px;
  border: 1px solid var(--line-strong);
  background: var(--bg-0);
  border-radius: 2px;
  margin-bottom: 8px;
}
.pad-combo-pill {
  padding: 2px 7px;
  border: 1px solid var(--ink-1);
  border-radius: 2px;
  font-size: 11px;
  font-weight: 700;
  cursor: pointer;
}

.float-menu {
  position: fixed;
  left: 58px;
  transform: translateY(-50%);
  z-index: 34;
  background: rgba(14, 14, 18, 0.97);
  border: 1px solid rgba(255, 255, 255, 0.28);
  border-radius: 4px;
  padding: 8px;
  display: grid;
  grid-template-columns: repeat(3, 68px);
  gap: 6px;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.58);
}
.fm-item {
  padding: 8px 4px;
  border-radius: 2px;
  border: 1px solid rgba(255, 255, 255, 0.16);
  color: #e4e4e7;
  font-size: 11px;
  text-align: center;
}
.fm-item.active { background: #f4f4f5; color: #09090b; font-weight: 700; }
.fm-item.danger { border-color: rgba(255, 255, 255, 0.45); color: #fff; }

.vp-reset-chip {
  position: fixed;
  top: 8px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 32;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 4px 10px;
  border-radius: 2px;
  background: rgba(244, 244, 245, 0.92);
  color: #09090b;
  font-size: 10.5px;
  font-weight: 700;
}

.gesture-hint {
  position: fixed;
  bottom: 14px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 26;
  background: rgba(12, 12, 15, 0.82);
  border: 1px solid rgba(255, 255, 255, 0.26);
  color: #f4f4f5;
  padding: 6px 12px;
  border-radius: 2px;
  font-size: 10.5px;
  white-space: nowrap;
  max-width: 92vw;
  overflow: hidden;
  text-overflow: ellipsis;
}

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

/* Gamepad editor bars & add-button modal */
.pad-prof-sel { width: 122px; padding: 3px 6px; font-size: 11px; }
.pad-sens-ctrl { display: inline-flex; align-items: center; gap: 4px; font-size: 11px; white-space: nowrap; }
.pad-sens-val { min-width: 28px; color: #e4e4e7; }

.pad-inspector-bar {
  position: fixed;
  bottom: calc(10px + env(safe-area-inset-bottom));
  left: 50%;
  transform: translateX(-50%);
  z-index: 29;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 7px 12px;
  background: rgba(16, 16, 19, 0.95);
  border: 1px solid rgba(255, 255, 255, 0.3);
  border-radius: 3px;
  color: #f4f4f5;
  font-size: 11px;
  max-width: 94vw;
}
.pad-insp-name { min-width: 68px; font-weight: 700; color: #f4f4f5; }
.pad-insp-slider { display: inline-flex; align-items: center; gap: 4px; white-space: nowrap; }
.pad-shape-group { display: inline-flex; gap: 3px; }
.pad-shape-opt {
  width: 26px;
  height: 24px;
  border-radius: 2px;
  border: 1px solid rgba(255, 255, 255, 0.24);
  background: rgba(255, 255, 255, 0.04);
  color: #d4d4d8;
  display: grid;
  place-items: center;
}
.pad-shape-opt.active { background: #f4f4f5; color: #09090b; border-color: #f4f4f5; }
.pad-shape-opt:disabled { opacity: 0.35; cursor: not-allowed; }
.pad-shape-glyph { display: block; border: 1.5px solid currentColor; }
.pad-shape-glyph.g-circle { width: 12px; height: 12px; border-radius: 50%; }
.pad-shape-glyph.g-square { width: 11px; height: 11px; border-radius: 2px; }
.pad-shape-glyph.g-pill { width: 15px; height: 9px; border-radius: 99px; }
.pad-shape-glyph.g-diamond { width: 9px; height: 9px; border-radius: 1px; transform: rotate(45deg); }

.pad-add-modal { width: min(500px, 96vw); max-height: 86vh; overflow-y: auto; }
.pad-add-sec { margin-bottom: 12px; }
.pad-add-lbl { font-size: 11px; font-weight: 600; color: var(--ink-2); margin-bottom: 6px; }
.pad-grp-title { font-size: 10px; color: var(--ink-3); margin-bottom: 4px; letter-spacing: 0.06em; }
.pad-key-scroll { max-height: 210px; overflow-y: auto; padding-right: 4px; }
.pad-key-grid { display: flex; flex-wrap: wrap; gap: 4px; }
.pad-pick-key {
  min-width: 34px;
  height: 28px;
  padding: 0 8px;
  border-radius: 2px;
  border: 1px solid var(--line-strong);
  background: var(--bg-2);
  color: var(--ink-1);
  font-size: 11px;
  font-weight: 600;
}
.pad-pick-key.active { background: var(--primary-bg); color: var(--primary-fg); border-color: var(--primary-bg); }
.pad-add-preview {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 7px 10px;
  background: var(--bg-0);
  border: 1px solid var(--line);
  border-radius: 2px;
  margin-bottom: 12px;
  font-size: 11.5px;
  color: var(--ink-2);
}
.pad-add-preview b { color: var(--ink-1); }
</style>
