export type PlatformKind = 'pc' | 'android' | 'web';

export interface LocalHostStatus {
  running: boolean;
  serviceInstalled: boolean;
  serviceRunning?: boolean;
  pid: number;
  lastLog: string;
  serverUrl: string;
  deviceName: string;
  error?: string;
}

export interface LocalPrivacyConfig {
  mode: 'black' | 'brand' | 'image';
  fit: 'cover' | 'contain' | 'center';
  hasImage: boolean;
}

export interface UpdateProgressEvent {
  stage: 'downloading' | 'verifying' | 'applying' | 'need_permission' | 'ready_to_install' | 'done' | 'error';
  percent: number;
  message: string;
}

interface WailsAppBinding {
  GetVersion?: () => Promise<string>;
  WindowMinimize?: () => Promise<void>;
  WindowToggleMaximize?: () => Promise<void>;
  WindowSetSizeMode?: (mode: 'large' | 'small') => Promise<void>;
  WindowHideToTray?: () => Promise<void>;
  WindowQuit?: () => Promise<void>;
  GetHostStatus?: () => Promise<LocalHostStatus>;
  StartLocalHost?: (serverUrl: string, hostToken: string, deviceName: string, insecure: boolean) => Promise<LocalHostStatus>;
  StopLocalHost?: () => Promise<LocalHostStatus>;
  InstallHostService?: (serverUrl: string, hostToken: string, deviceName: string, insecure: boolean) => Promise<string>;
  UninstallHostService?: () => Promise<string>;
  SetGlobalHotkeyHook?: (enabled: boolean) => Promise<boolean>;
  IsWindowForeground?: () => Promise<boolean>;
  SetAutoStart?: (enabled: boolean) => Promise<boolean>;
  GetAutoStart?: () => Promise<boolean>;
  GetLocalPrivacyConfig?: () => Promise<LocalPrivacyConfig>;
  SetLocalPrivacyConfig?: (mode: string, fit: string) => Promise<LocalPrivacyConfig>;
  SaveLocalPrivacyImage?: (base64Data: string, fit: string) => Promise<LocalPrivacyConfig>;
  ClearLocalPrivacyImage?: () => Promise<LocalPrivacyConfig>;
  SyncTrayContext?: (serverUrl: string, hostToken: string, deviceName: string, insecure: boolean) => Promise<void>;
  FetchUpdateManifest?: (urls: string[]) => Promise<{ body: string; usedUrl: string }>;
  DownloadAndApplyUpdate?: (url: string, sha256: string) => Promise<void>;
  DownloadAndApplyUpdateCandidates?: (urls: string[], sha256: string) => Promise<void>;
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
  fetchUpdateManifest?: (urlsJson: string) => string;
  fetchUpdateManifestAsync?: (reqId: string, urlsJson: string) => void;
  hasDownloadedAPK?: (sha256: string) => boolean;
  clearDownloadedAPK?: () => void;
  setUpdateTargetVersion?: (version: string) => void;
  installDownloadedAPK?: (sha256: string) => void;
  downloadAndInstallAPK?: (url: string, sha256: string) => void;
  downloadAndInstallAPKCandidates?: (urlsJson: string, sha256: string) => void;
  openExternal?: (url: string) => void;
  copyText?: (text: string) => void;
  startFileSave?: (id: string, filename: string) => boolean;
  writeFileChunk?: (id: string, base64Chunk: string) => boolean;
  finishFileSave?: (id: string, expectedSize: number, expectedSha256: string) => string;
  finishFileSaveAsync?: (reqId: string, id: string, expectedSize: number, expectedSha256: string) => void;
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
    __plumeOnManifestResult?: (reqId: string, rawJson: string) => void;
    __plumeOnFileSaveResult?: (reqId: string, resultJson: string) => void;
    __plumeOnAppResume?: () => void;
    __plumeOnBackPressed?: () => boolean;
    __plumeOnImeHeight?: (heightPx: number, containerResized?: boolean) => void;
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
  return '0.1.11';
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

export function setWindowSizeMode(mode: 'large' | 'small'): void {
  if (window.go?.main?.App?.WindowSetSizeMode) {
    void window.go.main.App.WindowSetSizeMode(mode);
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

export async function isWindowForeground(): Promise<boolean> {
  if (window.go?.main?.App?.IsWindowForeground) {
    try {
      return Boolean(await window.go.main.App.IsWindowForeground());
    } catch {}
  }
  return typeof document === 'undefined' ? true : document.hasFocus();
}

export function onWindowForegroundChange(cb: (foreground: boolean) => void): () => void {
  const off = window.runtime?.EventsOn?.('window:foreground', (data) => {
    if (typeof data === 'boolean') cb(data);
  });
  return () => off?.();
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

export async function syncTrayContext(
  serverUrl: string,
  hostToken: string,
  deviceName: string,
  insecure: boolean,
): Promise<void> {
  if (window.go?.main?.App?.SyncTrayContext) {
    try {
      await window.go.main.App.SyncTrayContext(serverUrl, hostToken, deviceName, insecure);
    } catch {}
  }
}

export function onTrayAction(cb: (action: string) => void): () => void {
  const off = window.runtime?.EventsOn?.('tray:action', (data) => {
    if (typeof data === 'string') cb(data);
  });
  return () => off?.();
}

const pendingManifestCallbacks = new Map<string, (rawJson: string) => void>();

function ensureManifestDispatcher(): void {
  if (typeof window === 'undefined') return;
  if (window.__plumeOnManifestResult !== dispatchManifestResult) {
    window.__plumeOnManifestResult = dispatchManifestResult;
  }
}

function dispatchManifestResult(reqId: string, rawJson: string): void {
  const cb = pendingManifestCallbacks.get(reqId);
  if (!cb) return;
  pendingManifestCallbacks.delete(reqId);
  cb(rawJson);
}

export async function fetchNativeUpdateManifest(
  urls: string[],
): Promise<{ body: string; usedUrl: string } | null> {
  const p = detectPlatform();
  if (p === 'pc' && window.go?.main?.App?.FetchUpdateManifest) {
    return window.go.main.App.FetchUpdateManifest(urls);
  }
  if (p === 'android' && window.PlumeAndroid) {
    if (window.PlumeAndroid.fetchUpdateManifestAsync) {
      ensureManifestDispatcher();
      const reqId = `mf_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`;
      const raw = await new Promise<string>((resolve, reject) => {
        const timer = setTimeout(() => {
          if (pendingManifestCallbacks.delete(reqId)) {
            reject(new Error('拉取更新清单超时'));
          }
        }, 25000);
        pendingManifestCallbacks.set(reqId, (json: string) => {
          clearTimeout(timer);
          resolve(json);
        });
        try {
          window.PlumeAndroid?.fetchUpdateManifestAsync?.(reqId, JSON.stringify(urls));
        } catch (err) {
          clearTimeout(timer);
          pendingManifestCallbacks.delete(reqId);
          reject(err instanceof Error ? err : new Error('拉取更新清单失败'));
        }
      });
      const parsed = JSON.parse(raw) as { ok?: boolean; body?: string; usedUrl?: string; error?: string };
      if (!parsed.ok || !parsed.body) {
        throw new Error(parsed.error || '无法拉取更新清单');
      }
      return { body: parsed.body, usedUrl: parsed.usedUrl || urls[0] || '' };
    }
    if (window.PlumeAndroid.fetchUpdateManifest) {
      const raw = window.PlumeAndroid.fetchUpdateManifest(JSON.stringify(urls));
      const parsed = JSON.parse(raw) as { ok?: boolean; body?: string; usedUrl?: string; error?: string };
      if (!parsed.ok || !parsed.body) {
        throw new Error(parsed.error || '无法拉取更新清单');
      }
      return { body: parsed.body, usedUrl: parsed.usedUrl || urls[0] || '' };
    }
  }
  return null;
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

export function hasDownloadedUpdateAPK(sha256: string): boolean {
  if (detectPlatform() === 'android' && window.PlumeAndroid?.hasDownloadedAPK) {
    try {
      return Boolean(window.PlumeAndroid.hasDownloadedAPK(sha256 || ''));
    } catch {}
  }
  return false;
}

export function clearDownloadedUpdateAPK(): void {
  if (detectPlatform() === 'android' && window.PlumeAndroid?.clearDownloadedAPK) {
    try {
      window.PlumeAndroid.clearDownloadedAPK();
    } catch {}
  }
}

export function setUpdateTargetVersion(version: string): void {
  if (detectPlatform() === 'android' && window.PlumeAndroid?.setUpdateTargetVersion) {
    try {
      window.PlumeAndroid.setUpdateTargetVersion(version || '');
    } catch {}
  }
}

export async function getLocalPrivacyConfig(): Promise<LocalPrivacyConfig | null> {
  if (window.go?.main?.App?.GetLocalPrivacyConfig) {
    try {
      return await window.go.main.App.GetLocalPrivacyConfig();
    } catch {}
  }
  return null;
}

export async function setLocalPrivacyConfig(mode: string, fit: string): Promise<LocalPrivacyConfig | null> {
  if (window.go?.main?.App?.SetLocalPrivacyConfig) {
    return window.go.main.App.SetLocalPrivacyConfig(mode, fit);
  }
  return null;
}

export async function saveLocalPrivacyImage(base64Data: string, fit: string): Promise<LocalPrivacyConfig | null> {
  if (window.go?.main?.App?.SaveLocalPrivacyImage) {
    return window.go.main.App.SaveLocalPrivacyImage(base64Data, fit);
  }
  return null;
}

export async function clearLocalPrivacyImage(): Promise<LocalPrivacyConfig | null> {
  if (window.go?.main?.App?.ClearLocalPrivacyImage) {
    return window.go.main.App.ClearLocalPrivacyImage();
  }
  return null;
}

export function installDownloadedUpdateAPK(sha256: string): boolean {
  if (detectPlatform() === 'android' && window.PlumeAndroid?.installDownloadedAPK) {
    try {
      window.PlumeAndroid.installDownloadedAPK(sha256 || '');
      return true;
    } catch {}
  }
  return false;
}

export async function applyUpdate(
  urlOrList: string | string[],
  sha256: string,
  onProgress: (evt: UpdateProgressEvent) => void,
): Promise<void> {
  const urls = Array.isArray(urlOrList) ? urlOrList.filter(Boolean) : [urlOrList].filter(Boolean);
  const firstUrl = urls[0] || '';
  const p = detectPlatform();
  window.__plumeOnUpdateProgress = onProgress;
  if (p === 'pc' && window.go?.main?.App) {
    const off = window.runtime?.EventsOn?.('update:progress', (data) => {
      if (data && typeof data === 'object') onProgress(data as UpdateProgressEvent);
    });
    try {
      if (window.go.main.App.DownloadAndApplyUpdateCandidates) {
        await window.go.main.App.DownloadAndApplyUpdateCandidates(urls, sha256);
      } else if (window.go.main.App.DownloadAndApplyUpdate) {
        await window.go.main.App.DownloadAndApplyUpdate(firstUrl, sha256);
      }
    } finally {
      off?.();
    }
    return;
  }
  if (p === 'android' && window.PlumeAndroid) {
    if (window.PlumeAndroid.downloadAndInstallAPKCandidates) {
      window.PlumeAndroid.downloadAndInstallAPKCandidates(JSON.stringify(urls), sha256);
      return;
    }
    if (window.PlumeAndroid.downloadAndInstallAPK) {
      window.PlumeAndroid.downloadAndInstallAPK(firstUrl, sha256);
      return;
    }
  }
  if (firstUrl) {
    window.open(firstUrl, '_blank', 'noopener');
  }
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
