export type PlatformKind = 'pc' | 'android' | 'web';

export interface LocalHostStatus {
  running: boolean;
  serviceInstalled: boolean;
  pid: number;
  lastLog: string;
  serverUrl: string;
  deviceName: string;
  error?: string;
}

export interface UpdateProgressEvent {
  stage: 'downloading' | 'verifying' | 'applying' | 'done' | 'error';
  percent: number;
  message: string;
}

interface WailsAppBinding {
  GetVersion?: () => Promise<string>;
  WindowMinimize?: () => Promise<void>;
  WindowToggleMaximize?: () => Promise<void>;
  WindowHideToTray?: () => Promise<void>;
  WindowQuit?: () => Promise<void>;
  GetHostStatus?: () => Promise<LocalHostStatus>;
  StartLocalHost?: (serverUrl: string, hostToken: string, deviceName: string, insecure: boolean) => Promise<LocalHostStatus>;
  StopLocalHost?: () => Promise<LocalHostStatus>;
  InstallHostService?: (serverUrl: string, hostToken: string, deviceName: string, insecure: boolean) => Promise<string>;
  UninstallHostService?: () => Promise<string>;
  SetGlobalHotkeyHook?: (enabled: boolean) => Promise<boolean>;
  SetAutoStart?: (enabled: boolean) => Promise<boolean>;
  GetAutoStart?: () => Promise<boolean>;
  DownloadAndApplyUpdate?: (url: string, sha256: string) => Promise<void>;
  TrustCertHost?: (host: string, allow: boolean) => Promise<void>;
  ResolveServerURL?: (rawUrl: string) => Promise<string>;
  OpenExternal?: (url: string) => Promise<void>;
}

interface AndroidBridge {
  getVersion?: () => string;
  setOrientation?: (mode: 'landscape' | 'portrait' | 'portrait_lock' | 'auto') => void;
  setImmersive?: (enabled: boolean) => void;
  setKeepScreenOn?: (enabled: boolean) => void;
  hideSoftKeyboard?: () => void;
  trustCertHost?: (host: string, allow: boolean) => void;
  downloadAndInstallAPK?: (url: string, sha256: string) => void;
  openExternal?: (url: string) => void;
  copyText?: (text: string) => void;
  startFileSave?: (id: string, filename: string) => boolean;
  writeFileChunk?: (id: string, base64Chunk: string) => boolean;
  finishFileSave?: (id: string, expectedSize: number, expectedSha256: string) => string;
  cancelFileSave?: (id: string) => void;
}

declare global {
  interface Window {
    go?: { main?: { App?: WailsAppBinding } };
    runtime?: {
      EventsOn?: (eventName: string, cb: (data: unknown) => void) => () => void;
      WindowMinimise?: () => void;
      WindowToggleMaximise?: () => void;
      Hide?: () => void;
    };
    PlumeAndroid?: AndroidBridge;
    __plumeOnUpdateProgress?: (evt: UpdateProgressEvent) => void;
    __plumeOnBackPressed?: () => boolean;
    __plumeOnImeHeight?: (heightPx: number) => void;
  }
}

export function detectPlatform(): PlatformKind {
  if (typeof window !== 'undefined') {
    if (window.go?.main?.App) return 'pc';
    if (window.PlumeAndroid) return 'android';
  }
  return 'web';
}

export async function getAppVersion(): Promise<string> {
  const p = detectPlatform();
  if (p === 'pc' && window.go?.main?.App?.GetVersion) {
    try {
      return await window.go.main.App.GetVersion();
    } catch {}
  }
  if (p === 'android' && window.PlumeAndroid?.getVersion) {
    try {
      return window.PlumeAndroid.getVersion();
    } catch {}
  }
  return '0.1.2';
}

export function minimizeWindow(): void {
  if (window.go?.main?.App?.WindowMinimize) {
    void window.go.main.App.WindowMinimize();
  } else {
    window.runtime?.WindowMinimise?.();
  }
}

export function toggleMaximizeWindow(): void {
  if (window.go?.main?.App?.WindowToggleMaximize) {
    void window.go.main.App.WindowToggleMaximize();
  } else {
    window.runtime?.WindowToggleMaximise?.();
  }
}

export function hideToTray(): void {
  if (window.go?.main?.App?.WindowHideToTray) {
    void window.go.main.App.WindowHideToTray();
  } else {
    window.runtime?.Hide?.();
  }
}

export function quitApp(): void {
  if (window.go?.main?.App?.WindowQuit) {
    void window.go.main.App.WindowQuit();
  } else {
    window.runtime?.Hide?.();
  }
}

export async function getLocalHostStatus(): Promise<LocalHostStatus | null> {
  if (window.go?.main?.App?.GetHostStatus) {
    return window.go.main.App.GetHostStatus();
  }
  return null;
}

export async function startLocalHost(
  serverUrl: string,
  hostToken: string,
  deviceName: string,
  insecure: boolean,
): Promise<LocalHostStatus | null> {
  if (window.go?.main?.App?.StartLocalHost) {
    return window.go.main.App.StartLocalHost(serverUrl, hostToken, deviceName, insecure);
  }
  return null;
}

export async function stopLocalHost(): Promise<LocalHostStatus | null> {
  if (window.go?.main?.App?.StopLocalHost) {
    return window.go.main.App.StopLocalHost();
  }
  return null;
}

export async function installHostService(
  serverUrl: string,
  hostToken: string,
  deviceName: string,
  insecure: boolean,
): Promise<string> {
  if (window.go?.main?.App?.InstallHostService) {
    return window.go.main.App.InstallHostService(serverUrl, hostToken, deviceName, insecure);
  }
  throw new Error('仅 Windows PC 客户端支持一键安装系统服务');
}

export async function uninstallHostService(): Promise<string> {
  if (window.go?.main?.App?.UninstallHostService) {
    return window.go.main.App.UninstallHostService();
  }
  throw new Error('仅 Windows PC 客户端支持卸载系统服务');
}

export async function setGlobalHotkeyHook(enabled: boolean): Promise<boolean> {
  if (window.go?.main?.App?.SetGlobalHotkeyHook) {
    return window.go.main.App.SetGlobalHotkeyHook(enabled);
  }
  return false;
}

export async function getAutoStart(): Promise<boolean> {
  if (window.go?.main?.App?.GetAutoStart) {
    return window.go.main.App.GetAutoStart();
  }
  return false;
}

export async function setAutoStart(enabled: boolean): Promise<boolean> {
  if (window.go?.main?.App?.SetAutoStart) {
    return window.go.main.App.SetAutoStart(enabled);
  }
  return false;
}

export function setRemoteMobileMode(active: boolean): void {
  if (window.PlumeAndroid) {
    window.PlumeAndroid.setOrientation?.(active ? 'landscape' : 'portrait');
    window.PlumeAndroid.setImmersive?.(active);
    window.PlumeAndroid.setKeepScreenOn?.(active);
  }
}

export function setAndroidOrientation(mode: 'landscape' | 'portrait' | 'portrait_lock' | 'auto'): void {
  window.PlumeAndroid?.setOrientation?.(mode);
}

export function hideAndroidSoftKeyboard(): void {
  window.PlumeAndroid?.hideSoftKeyboard?.();
}

export async function trustCertHost(serverUrl: string, allow: boolean): Promise<void> {
  let host = serverUrl;
  try {
    host = new URL(/^https?:\/\//i.test(serverUrl) ? serverUrl : `https://${serverUrl}`).hostname;
  } catch {}
  if (window.go?.main?.App?.TrustCertHost) {
    await window.go.main.App.TrustCertHost(host, allow);
  }
  if (window.PlumeAndroid?.trustCertHost) {
    window.PlumeAndroid.trustCertHost(host, allow);
  }
}

export async function resolveEffectiveServerUrl(rawUrl: string): Promise<string> {
  if (window.go?.main?.App?.ResolveServerURL && rawUrl) {
    try {
      return await window.go.main.App.ResolveServerURL(rawUrl);
    } catch {}
  }
  return rawUrl;
}

export async function applyUpdate(
  url: string,
  sha256: string,
  onProgress: (evt: UpdateProgressEvent) => void,
): Promise<void> {
  const p = detectPlatform();
  window.__plumeOnUpdateProgress = onProgress;
  if (p === 'pc' && window.go?.main?.App?.DownloadAndApplyUpdate) {
    const off = window.runtime?.EventsOn?.('update:progress', (data) => {
      if (data && typeof data === 'object') onProgress(data as UpdateProgressEvent);
    });
    try {
      await window.go.main.App.DownloadAndApplyUpdate(url, sha256);
    } finally {
      off?.();
    }
    return;
  }
  if (p === 'android' && window.PlumeAndroid?.downloadAndInstallAPK) {
    window.PlumeAndroid.downloadAndInstallAPK(url, sha256);
    return;
  }
  window.open(url, '_blank', 'noopener');
  onProgress({ stage: 'done', percent: 100, message: '已在新窗口打开下载地址' });
}

export function openExternal(url: string): void {
  if (window.go?.main?.App?.OpenExternal) {
    void window.go.main.App.OpenExternal(url);
  } else if (window.PlumeAndroid?.openExternal) {
    window.PlumeAndroid.openExternal(url);
  } else {
    window.open(url, '_blank', 'noopener');
  }
}

export function extractErrorMessage(e: unknown, fallback = '操作失败'): string {
  if (typeof e === 'string' && e.trim()) return e;
  if (e instanceof Error && e.message) return e.message;
  return fallback;
}

export async function copyToClipboard(text: string): Promise<boolean> {
  if (!text) return false;
  if (window.PlumeAndroid?.copyText) {
    try {
      window.PlumeAndroid.copyText(text);
      return true;
    } catch {}
  }
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

export function onHostStatusEvent(cb: (st: LocalHostStatus) => void): () => void {
  const off = window.runtime?.EventsOn?.('host:status', (data) => {
    if (data && typeof data === 'object') {
      cb(data as LocalHostStatus);
    }
  });
  return () => off?.();
}

export function onHotkeyEvent(cb: (evt: { code: string; down: boolean }) => void): () => void {
  const off = window.runtime?.EventsOn?.('hotkey:key', (data) => {
    if (data && typeof data === 'object') {
      const rec = data as { code?: unknown; down?: unknown };
      if (typeof rec.code === 'string') {
        cb({ code: rec.code, down: Boolean(rec.down) });
      }
    }
  });
  return () => off?.();
}
