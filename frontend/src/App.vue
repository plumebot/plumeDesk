<script setup lang="ts">
import { onMounted, onBeforeUnmount, defineAsyncComponent, watch, ref } from 'vue';
import {
  state,
  activeServer,
  initAppMeta,
  setServerToken,
  setCachedDevices,
  toast,
  type DeviceInfo,
} from '@/stores/app';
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
    } else if (state.view === 'main') {
      mainShellRef.value?.handleFileSessionStopped(reason);
    }
  },
  onError(msg: string, raw?: { code?: string }) {
    if (state.view === 'main') {
      mainShellRef.value?.handleFileSessionError(msg, raw);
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

function onAuthenticated(scope: 'onboarding' | 'full') {
  if (scope === 'onboarding') {
    state.view = 'onboarding';
    return;
  }
  state.view = 'main';
  applyInitialWindowMode();
  connectSignaling();
  void refreshHostStatus();
  syncCurrentTrayContext();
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

function handleAppResume() {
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
