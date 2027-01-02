import { reactive, computed } from 'vue';
import {
  DEFAULT_GITHUB_REPO,
  type UpdateCheckResult,
} from '@/core/updater';
import { detectPlatform, getAppVersion, type LocalHostStatus, type UpdateProgressEvent } from '@/bridge/native';

export type ThemeMode = 'dark' | 'light';
export type ViewName = 'login' | 'onboarding' | 'main' | 'remote';
export type MainPane = 'devices' | 'files' | 'security' | 'settings';

export interface ServerProfile {
  id: string;
  name: string;
  url: string; // "" means same-origin web deployment
  allowSelfSigned: boolean;
  lastRttMs?: number;
}

export interface DeviceInfo {
  device_id: string;
  device_name: string;
  note?: string;
  group?: string;
  mac_address?: string;
  width: number;
  height: number;
  encoder: string;
  hevc_supported?: boolean;
  online: boolean;
  last_seen?: number;
  busy: boolean;
}

export interface KbShortcutItem {
  label: string;
  combo: string;
}

export type DockActionId =
  | 'keyboard'
  | 'mouse'
  | 'touchMode'
  | 'pan'
  | 'gamepad'
  | 'padEdit'
  | 'orientation'
  | 'reset'
  | 'files'
  | 'drawer'
  | 'mute'
  | 'clip'
  | 'pcKb'
  | 'privacy'
  | 'cad';

export const DEFAULT_DOCK_PINNED: DockActionId[] = ['keyboard', 'mouse', 'touchMode', 'pan'];
export const MAX_DOCK_PINNED = 6;

export const DEFAULT_PHONE_KB_SHORTCUTS: KbShortcutItem[] = [
  { label: 'Ctrl+C', combo: 'ControlLeft+KeyC' },
  { label: 'Ctrl+V', combo: 'ControlLeft+KeyV' },
  { label: 'Ctrl+A', combo: 'ControlLeft+KeyA' },
  { label: 'Ctrl+Z', combo: 'ControlLeft+KeyZ' },
  { label: 'Esc', combo: 'Escape' },
  { label: 'Tab', combo: 'Tab' },
  { label: '←', combo: 'ArrowLeft' },
  { label: '↑', combo: 'ArrowUp' },
  { label: '↓', combo: 'ArrowDown' },
  { label: '→', combo: 'ArrowRight' },
];

export const DEFAULT_PC_KB_SHORTCUTS: KbShortcutItem[] = [
  { label: 'Ctrl+C', combo: 'ControlLeft+KeyC' },
  { label: 'Ctrl+V', combo: 'ControlLeft+KeyV' },
  { label: 'Ctrl+X', combo: 'ControlLeft+KeyX' },
  { label: 'Ctrl+A', combo: 'ControlLeft+KeyA' },
  { label: 'Ctrl+Z', combo: 'ControlLeft+KeyZ' },
  { label: 'Ctrl+S', combo: 'ControlLeft+KeyS' },
  { label: 'Alt+Tab', combo: 'AltLeft+Tab' },
  { label: 'Win+D', combo: 'MetaLeft+KeyD' },
  { label: 'Alt+F4', combo: 'AltLeft+F4' },
  { label: '任务管理', combo: 'ControlLeft+ShiftLeft+Escape' },
  { label: 'Ctrl+Alt+Del', combo: 'ControlLeft+AltLeft+Delete' },
];

export interface Prefs {
  mode: 'office' | 'game';
  fps: number;
  bitrateMbps: number;
  autoBitrate: boolean;
  scaleHeight: number;
  codec: 'h264' | 'h265';
  touchMode: 'trackpad' | 'direct';
  autoClip: boolean;
  physicalGamepad: boolean;
  globalHotkeys: boolean;
  windowSizeMode: 'large' | 'small';
  dockPinnedIds: DockActionId[];
  phoneKbShortcuts: KbShortcutItem[];
  pcKbShortcuts: KbShortcutItem[];
}

export interface UpdateSettings {
  repo: string;
  channel: 'stable' | 'main';
  cnAccel: boolean;
  customMirror: string;
  autoCheck: boolean;
}

const STORAGE_KEYS = {
  theme: 'plume_theme',
  servers: 'plume_servers',
  activeServerId: 'plume_active_server_id',
  tokenMap: 'plume_tokens',
  prefs: 'plume_prefs',
  update: 'plume_update_settings',
  devicesCache: 'plume_devices_cache',
  privacyDevicePrefs: 'plume_privacy_prefs',
};

function loadJSON<T>(key: string, fallback: T): T {
  try {
    const raw = localStorage.getItem(key);
    return raw ? (JSON.parse(raw) as T) : fallback;
  } catch {
    return fallback;
  }
}

function saveJSON(key: string, val: unknown): void {
  try {
    localStorage.setItem(key, JSON.stringify(val));
  } catch {}
}

const DEFAULT_PREFS: Prefs = {
  mode: 'office',
  fps: 60,
  bitrateMbps: 4,
  autoBitrate: true,
  scaleHeight: 0,
  codec: 'h264',
  touchMode: 'trackpad',
  autoClip: true,
  physicalGamepad: true,
  globalHotkeys: false,
  windowSizeMode: 'large',
  dockPinnedIds: [...DEFAULT_DOCK_PINNED],
  phoneKbShortcuts: DEFAULT_PHONE_KB_SHORTCUTS.map((x) => ({ ...x })),
  pcKbShortcuts: DEFAULT_PC_KB_SHORTCUTS.map((x) => ({ ...x })),
};

const DEFAULT_UPDATE_SETTINGS: UpdateSettings = {
  repo: DEFAULT_GITHUB_REPO,
  channel: 'stable',
  cnAccel: true,
  customMirror: '',
  autoCheck: true,
};

function initialServers(): ServerProfile[] {
  const saved = loadJSON<unknown>(STORAGE_KEYS.servers, []);
  if (Array.isArray(saved) && saved.length > 0) {
    const valid = saved.filter(
      (s): s is ServerProfile => Boolean(s && typeof s === 'object' && typeof (s as ServerProfile).id === 'string'),
    );
    if (valid.length > 0) return valid;
  }
  const plat = detectPlatform();
  if (plat === 'web' && typeof window !== 'undefined' && window.location?.origin?.startsWith('http')) {
    return [
      {
        id: 'default-origin',
        name: '当前服务器',
        url: '',
        allowSelfSigned: window.location.protocol === 'https:',
      },
    ];
  }
  return [
    {
      id: 'default-local',
      name: '默认服务器',
      url: 'http://127.0.0.1:8443',
      allowSelfSigned: true,
    },
  ];
}

const initServers = initialServers();
const savedActiveId = localStorage.getItem(STORAGE_KEYS.activeServerId) || '';
const initActiveId = initServers.some((s) => s.id === savedActiveId) ? savedActiveId : initServers[0].id;
const initTheme: ThemeMode =
  (localStorage.getItem(STORAGE_KEYS.theme) as ThemeMode) === 'light' ? 'light' : 'dark';

if (typeof document !== 'undefined') {
  document.documentElement.setAttribute('data-theme', initTheme);
  const meta = document.getElementById('meta-theme-color');
  if (meta) meta.setAttribute('content', initTheme === 'dark' ? '#09090b' : '#f4f4f5');
}

export const state = reactive({
  platform: detectPlatform(),
  appVersion: '0.1.11',
  theme: initTheme as ThemeMode,
  view: 'login' as ViewName,
  mainPane: 'devices' as MainPane,

  servers: initServers,
  activeServerId: initActiveId,
  tokenMap: loadJSON<Record<string, string>>(STORAGE_KEYS.tokenMap, {}),

  token: '',
  tokenScope: '' as '' | 'onboarding' | 'full',
  loginPasswordCache: '',
  suppressAutoLogin: false,
  serverName: 'PlumeDesk Server',
  serverVersion: '',
  accountName: 'admin',
  mustChangePassword: false,
  totpEnabled: false,
  recoveryRemaining: 0,
  turnPublicIP: '',
  turnPort: 3478,
  tlsMode: 'off',
  hostToken: '',

  wsState: 'closed' as 'closed' | 'open' | 'reconnecting' | 'error',
  devices: [] as DeviceInfo[],
  activeDevice: null as DeviceInfo | null,
  forceTakeover: false,
  fileSessionActive: false,
  fileTransferBusy: false,

  hostStatus: null as LocalHostStatus | null,

  prefs: { ...DEFAULT_PREFS, ...loadJSON<Partial<Prefs>>(STORAGE_KEYS.prefs, {}) },

  updateSettings: {
    ...DEFAULT_UPDATE_SETTINGS,
    ...loadJSON<Partial<UpdateSettings>>(STORAGE_KEYS.update, {}),
  },
  updateResult: null as UpdateCheckResult | null,
  updateProgress: null as UpdateProgressEvent | null,
  updateChecking: false,
  updateError: '',

  toastMessage: '',
});

export const isAppUpdating = computed(() =>
  Boolean(state.updateProgress && ['downloading', 'verifying', 'applying'].includes(state.updateProgress.stage)),
);

export const activeServer = computed<ServerProfile>(() => {
  return state.servers.find((s) => s.id === state.activeServerId) || state.servers[0];
});

export function applyTheme(mode: ThemeMode): void {
  state.theme = mode;
  document.documentElement.setAttribute('data-theme', mode);
  const meta = document.getElementById('meta-theme-color');
  if (meta) meta.setAttribute('content', mode === 'dark' ? '#09090b' : '#f4f4f5');
  try {
    localStorage.setItem(STORAGE_KEYS.theme, mode);
  } catch {}
}

export function toggleTheme(): void {
  applyTheme(state.theme === 'dark' ? 'light' : 'dark');
}

export function persistServers(): void {
  saveJSON(STORAGE_KEYS.servers, state.servers);
  try {
    localStorage.setItem(STORAGE_KEYS.activeServerId, state.activeServerId);
  } catch {}
}

export function clearSavedToken(serverId: string): void {
  delete state.tokenMap[serverId];
  saveJSON(STORAGE_KEYS.tokenMap, state.tokenMap);
}

export function setServerToken(serverId: string, token: string): void {
  if (serverId === activeServer.value?.id) {
    state.token = token;
  }
  if (token) {
    state.tokenMap[serverId] = token;
  } else {
    delete state.tokenMap[serverId];
  }
  saveJSON(STORAGE_KEYS.tokenMap, state.tokenMap);
}

export function getSavedToken(serverId: string): string {
  return state.tokenMap[serverId] || '';
}

export function persistPrefs(): void {
  saveJSON(STORAGE_KEYS.prefs, state.prefs);
}

export function persistUpdateSettings(): void {
  saveJSON(STORAGE_KEYS.update, state.updateSettings);
}

export function getCachedDevices(serverId: string): DeviceInfo[] {
  const map = loadJSON<Record<string, DeviceInfo[]>>(STORAGE_KEYS.devicesCache, {});
  const list = map[serverId];
  return Array.isArray(list) ? list : [];
}

export function setCachedDevices(serverId: string, devices: DeviceInfo[]): void {
  if (!serverId) return;
  const map = loadJSON<Record<string, DeviceInfo[]>>(STORAGE_KEYS.devicesCache, {});
  map[serverId] = devices;
  saveJSON(STORAGE_KEYS.devicesCache, map);
}

export function getDevicePrivacyPref(deviceId: string): boolean {
  if (!deviceId) return false;
  const map = loadJSON<Record<string, boolean>>(STORAGE_KEYS.privacyDevicePrefs, {});
  return Boolean(map[deviceId]);
}

export function setDevicePrivacyPref(deviceId: string, enabled: boolean): void {
  if (!deviceId) return;
  const map = loadJSON<Record<string, boolean>>(STORAGE_KEYS.privacyDevicePrefs, {});
  if (enabled) map[deviceId] = true;
  else delete map[deviceId];
  saveJSON(STORAGE_KEYS.privacyDevicePrefs, map);
}

let toastTimer: ReturnType<typeof setTimeout> | null = null;
export function toast(msg: string, ms = 2200): void {
  state.toastMessage = msg;
  if (toastTimer) clearTimeout(toastTimer);
  toastTimer = setTimeout(() => {
    state.toastMessage = '';
  }, ms);
}

export async function initAppMeta(): Promise<void> {
  applyTheme(state.theme);
  state.appVersion = await getAppVersion();
}
