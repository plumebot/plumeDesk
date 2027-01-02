<script setup lang="ts">
import { onMounted, onBeforeUnmount, defineAsyncComponent, watch, ref } from 'vue';
import {
  state,
  activeServer,
  initAppMeta,
  persistServers,
  setServerToken,
  clearSavedToken,
  setCachedDevices,
  toast,
  type DeviceInfo,
} from '@/stores/app';
import { pingServer, getProfile, type APIError } from '@/core/api';
import { PlumeClient, supportsWebRTCH265 } from '@/core/rtc.js';
import { checkForUpdates } from '@/core/updater';
import {
  clearDownloadedUpdateAPK,
  getLocalHostStatus,
  onHostStatusEvent,
  onTrayAction,
  resolveEffectiveServerUrl,
  setWindowSizeMode,
  syncTrayContext,
} from '@/bridge/native';
import ServerConnectView from './components/ServerConnectView.vue';
import MainShell from './components/MainShell.vue';

const OnboardingWizard = defineAsyncComponent(() => import('./components/OnboardingWizard.vue'));
const RemoteSessionView = defineAsyncComponent(() => import('./components/RemoteSessionView.vue'));
const mainShellRef = ref<InstanceType<typeof MainShell> | null>(null);
let restoredWindowMode = false;

const client = new PlumeClient({
  onWSState(st: 'closed' | 'open' | 'reconnecting' | 'error') {
    state.wsState = st;
  },
  onAuthOK() {
    // Ready
  },
  onAuthErr(msg: string, raw?: { code?: string }) {
    toast(msg);
    if (raw?.code === 'must_change_password') {
      state.view = 'onboarding';
      return;
    }
    setServerToken(activeServer.value.id, '');
    state.view = 'login';
  },
  onDevices(list: DeviceInfo[]) {
    state.devices = list;
    setCachedDevices(activeServer.value.id, list);
  },
  onWOLResult(msg: { message?: string; ok?: boolean }) {
    toast(msg.message || (msg.ok ? '已发送 WOL 唤醒包' : 'WOL 唤醒失败'));
  },
  onSessionStopped(reason: string) {
    if (state.view === 'remote') {
      toast(reason || '会话已断开');
      state.view = 'main';
      state.activeDevice = null;
      restoreWindowModePreference();
    } else if (state.view === 'main') {
      mainShellRef.value?.handleFileSessionStopped(reason);
    }
  },
  onError(msg: string, raw?: { code?: string }) {
    if (state.view === 'main') {
      if (mainShellRef.value?.handleFileSessionError(msg, raw)) {
        return;
      }
      toast(msg);
      return;
    }
    const isBusy = raw?.code === 'host_busy' || String(msg || '').includes('设备正在被其他客户端控制');
    if (isBusy && state.activeDevice) {
      if (confirm('该设备正在被其他客户端控制，是否强制接管当前会话？')) {
        state.forceTakeover = true;
        const reqCodec =
          state.prefs.codec === 'h265' && state.activeDevice.hevc_supported && supportsWebRTCH265()
            ? 'h265'
            : 'h264';
        client.startSession(state.activeDevice.device_id, {
          codec: reqCodec,
          force: true,
        });
        return;
      }
      client.stopSession(false);
      state.view = 'main';
      state.activeDevice = null;
      return;
    }
    toast(msg);
    if (state.view === 'remote' && !client.pc) {
      client.stopSession(false);
      state.view = 'main';
      state.activeDevice = null;
    }
  },
});

async function connectSignaling() {
  if (!state.token) return;
  const effectiveUrl = await resolveEffectiveServerUrl(activeServer.value.url);
  if (!state.token) return;
  client.connectWS(state.token, '', {
    serverUrl: effectiveUrl,
    allowReconnect: true,
  });
}

function syncCurrentTrayContext() {
  if (state.platform !== 'pc') return;
  void syncTrayContext(
    activeServer.value.url,
    state.hostToken || '',
    '',
    Boolean(activeServer.value.allowSelfSigned),
  );
}

function applyInitialWindowMode() {
  if (restoredWindowMode || state.platform !== 'pc') return;
  restoredWindowMode = true;
  if (state.prefs.windowSizeMode === 'small') {
    setWindowSizeMode('small');
  }
}

function restoreWindowModePreference() {
  if (state.platform !== 'pc') return;
  if (state.prefs.windowSizeMode === 'small') {
    setWindowSizeMode('small');
  }
}

function resetToLoginAfterInvalidAuth(serverId: string, message?: string) {
  client.closeWS();
  clearSavedToken(serverId);
  state.token = '';
  state.tokenScope = '';
  state.hostToken = '';
  state.devices = [];
  state.activeDevice = null;
  state.forceTakeover = false;
  state.view = 'login';
  if (message) toast(message);
}

function verifyFastResume(serverId: string, serverUrl: string, savedTok: string) {
  void Promise.allSettled([pingServer(serverUrl), getProfile(serverUrl, savedTok)]).then(([pingRes, profRes]) => {
    const srv = activeServer.value;
    if (!srv || srv.id !== serverId || state.token !== savedTok) return;
    if (pingRes.status === 'fulfilled') {
      const { info, rttMs } = pingRes.value;
      srv.lastRttMs = rttMs;
      persistServers();
      state.serverName = info.server_name;
      state.serverVersion = info.version || '';
      state.accountName = info.account_name;
      state.turnPublicIP = info.turn_public_ip;
      state.turnPort = info.turn_port;
      state.tlsMode = info.tls_mode;
      if (info.must_change_password) {
        resetToLoginAfterInvalidAuth(serverId, '检测到默认密码状态，请重新登录');
        return;
      }
    }
    if (profRes.status === 'fulfilled') {
      const prof = profRes.value;
      if (prof.scope === 'full') {
        state.serverVersion = prof.version || state.serverVersion;
        state.totpEnabled = prof.totp_enabled;
        state.mustChangePassword = prof.must_change_password;
        state.recoveryRemaining = prof.recovery_remaining;
        state.hostToken = prof.host_token || '';
      } else {
        resetToLoginAfterInvalidAuth(serverId);
      }
    } else {
      const err = profRes.reason as APIError | undefined;
      if (err?.status === 401 || err?.status === 403) {
        resetToLoginAfterInvalidAuth(serverId, '登录状态已过期，请重新登录');
      }
    }
  });
}

function onAuthenticated(scope: 'onboarding' | 'full', opts?: { fastResume?: boolean }) {
  if (scope === 'onboarding') {
    state.view = 'onboarding';
    return;
  }
  state.view = 'main';
  applyInitialWindowMode();
  connectSignaling();
  void refreshHostStatus();
  syncCurrentTrayContext();
  if (opts?.fastResume && activeServer.value?.id && activeServer.value?.url && state.token) {
    verifyFastResume(activeServer.value.id, activeServer.value.url, state.token);
  }
}

function onOnboardingDone() {
  state.view = 'main';
  applyInitialWindowMode();
  connectSignaling();
  void refreshHostStatus();
  syncCurrentTrayContext();
}

function onOnboardingBack() {
  state.token = '';
  state.tokenScope = '';
  state.loginPasswordCache = '';
  state.view = 'login';
}

function onConnectDevice(d: DeviceInfo, force = false) {
  if (state.fileTransferBusy) {
    if (!confirm('当前有文件传输任务正在进行，进入远控桌面将中断传输，确定继续吗？')) {
      return;
    }
  }
  if (state.fileSessionActive) {
    mainShellRef.value?.disconnectFileSession(true);
  }
  if (state.platform === 'pc' && state.prefs.windowSizeMode === 'small') {
    setWindowSizeMode('large');
  }
  state.activeDevice = d;
  state.forceTakeover = force;
  state.view = 'remote';
}

function onWOLDevice(d: DeviceInfo) {
  client.sendWOL(d.device_id, d.mac_address || '');
}

function onExitRemote() {
  state.view = 'main';
  state.activeDevice = null;
  state.forceTakeover = false;
  restoreWindowModePreference();
}

function onSwitchServer() {
  client.closeWS();
  state.devices = [];
  state.token = '';
  state.tokenScope = '';
  state.hostToken = '';
  state.loginPasswordCache = '';
  state.suppressAutoLogin = true;
  state.view = 'login';
}

function onLogout() {
  client.closeWS();
  setServerToken(activeServer.value.id, '');
  state.devices = [];
  state.tokenScope = '';
  state.hostToken = '';
  state.loginPasswordCache = '';
  state.suppressAutoLogin = true;
  state.view = 'login';
}

function onPasswordChanged(newToken: string) {
  client.updateToken(newToken);
}

async function refreshHostStatus() {
  if (state.platform === 'pc') {
    state.hostStatus = await getLocalHostStatus();
  }
}

function onRefreshDevices() {
  if (!state.token) return;
  const ok = client.refreshDevices();
  if (!ok) {
    void connectSignaling();
  }
}

let lastResumeTs = 0;
function handleAppResume() {
  const now = Date.now();
  if (now - lastResumeTs < 3000) return;
  lastResumeTs = now;
  if (state.view === 'main' && state.token) {
    client.ensureAliveAndRefresh();
  }
}

function onVisibilityChange() {
  if (!document.hidden) handleAppResume();
}

async function silentCheckUpdate() {
  if (state.platform === 'web' || !state.updateSettings.autoCheck) return;
  try {
    const res = await checkForUpdates({
      repo: state.updateSettings.repo,
      channel: state.updateSettings.channel,
      cnAccel: state.updateSettings.cnAccel,
      customMirror: state.updateSettings.customMirror,
      currentVersion: state.appVersion,
      platform: state.platform,
    });
    state.updateResult = res;
    if (state.platform === 'android' && !res.hasUpdate) {
      clearDownloadedUpdateAPK();
      state.updateProgress = null;
    }
  } catch {}
}

let offHostStatus: (() => void) | null = null;
let offTrayAction: (() => void) | null = null;
let updateDelayTimer: ReturnType<typeof setTimeout> | null = null;

watch(
  () => [state.hostToken, activeServer.value.url, activeServer.value.allowSelfSigned],
  () => {
    syncCurrentTrayContext();
  },
);

onMounted(async () => {
  window.__plumeOnUpdateProgress = (evt) => {
    state.updateProgress = evt;
    if (evt.stage === 'error' && evt.message) {
      toast(evt.message);
    }
  };
  window.__plumeOnAppResume = handleAppResume;
  document.addEventListener('visibilitychange', onVisibilityChange);
  window.addEventListener('online', handleAppResume);
  window.addEventListener('focus', handleAppResume);

  await Promise.all([initAppMeta(), refreshHostStatus()]);
  if (state.platform === 'pc') {
    offHostStatus = onHostStatusEvent((st) => {
      state.hostStatus = st;
    });
    offTrayAction = onTrayAction((action) => {
      if (state.view === 'remote') return;
      if (action === 'open-settings') {
        state.mainPane = 'settings';
      } else if (action === 'open-devices') {
        state.mainPane = 'devices';
      } else if (action === 'check-update') {
        state.mainPane = 'settings';
        void silentCheckUpdate().then(() => {
          if (state.updateResult) {
            toast(
              state.updateResult.hasUpdate
                ? `发现新版本 ${state.updateResult.latestVersion}`
                : `当前已是最新版本 (${state.updateResult.currentVersion})`,
            );
          }
        });
      }
    });
  }
  updateDelayTimer = setTimeout(() => {
    updateDelayTimer = null;
    void silentCheckUpdate();
  }, 2500);
  if ('serviceWorker' in navigator && state.platform === 'web') {
    navigator.serviceWorker.register('./sw.js').catch(() => {});
  }
});

onBeforeUnmount(() => {
  if (updateDelayTimer) {
    clearTimeout(updateDelayTimer);
    updateDelayTimer = null;
  }
  document.removeEventListener('visibilitychange', onVisibilityChange);
  window.removeEventListener('online', handleAppResume);
  window.removeEventListener('focus', handleAppResume);
  window.__plumeOnAppResume = undefined;
  window.__plumeOnUpdateProgress = undefined;
  offHostStatus?.();
  offTrayAction?.();
  client.closeWS();
});
</script>

<template>
  <ServerConnectView v-if="state.view === 'login'" @authenticated="onAuthenticated" />
  <OnboardingWizard
    v-else-if="state.view === 'onboarding'"
    @done="onOnboardingDone"
    @back-to-login="onOnboardingBack"
  />
  <RemoteSessionView
    v-else-if="state.view === 'remote' && state.activeDevice"
    :client="client"
    :device="state.activeDevice"
    :force="state.forceTakeover"
    @exit="onExitRemote"
  />
  <MainShell
    ref="mainShellRef"
    v-else
    :client="client"
    @connect-device="onConnectDevice"
    @wol-device="onWOLDevice"
    @refresh-devices="onRefreshDevices"
    @switch-server="onSwitchServer"
    @logout="onLogout"
    @password-changed="onPasswordChanged"
  />

  <div v-if="state.toastMessage" class="toast">{{ state.toastMessage }}</div>
</template>
