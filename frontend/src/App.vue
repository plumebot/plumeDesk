<script setup lang="ts">
import { onMounted, onBeforeUnmount } from 'vue';
import {
  state,
  activeServer,
  initAppMeta,
  setServerToken,
  toast,
  type DeviceInfo,
} from '@/stores/app';
import { PlumeClient } from '@/core/rtc.js';
import { checkForUpdates } from '@/core/updater';
import { getLocalHostStatus } from '@/bridge/native';
import ServerConnectView from './components/ServerConnectView.vue';
import OnboardingWizard from './components/OnboardingWizard.vue';
import MainShell from './components/MainShell.vue';
import RemoteSessionView from './components/RemoteSessionView.vue';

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
  },
  onWOLResult(msg: { message?: string; ok?: boolean }) {
    toast(msg.message || (msg.ok ? '已发送 WOL 唤醒包' : 'WOL 唤醒失败'));
  },
  onSessionStopped(reason: string) {
    if (state.view === 'remote') {
      toast(reason || '会话已断开');
      state.view = 'main';
      state.activeDevice = null;
    }
  },
  onError(msg: string, raw?: { code?: string }) {
    const isBusy = raw?.code === 'host_busy' || String(msg || '').includes('设备正在被其他客户端控制');
    if (isBusy && state.activeDevice) {
      if (confirm('该设备正在被其他客户端控制，是否强制接管当前会话？')) {
        state.forceTakeover = true;
        client.startSession(state.activeDevice.device_id, {
          codec: state.prefs.codec,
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
  },
});

function connectSignaling() {
  if (!state.token) return;
  client.connectWS(state.token, '', {
    serverUrl: activeServer.value.url,
    allowReconnect: true,
  });
}

function onAuthenticated(scope: 'onboarding' | 'full') {
  if (scope === 'onboarding') {
    state.view = 'onboarding';
    return;
  }
  state.view = 'main';
  connectSignaling();
  void refreshHostStatus();
}

function onOnboardingDone() {
  state.view = 'main';
  connectSignaling();
  void refreshHostStatus();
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
  state.view = 'login';
}

function onLogout() {
  client.closeWS();
  setServerToken(activeServer.value.id, '');
  state.devices = [];
  state.view = 'login';
}

async function refreshHostStatus() {
  if (state.platform === 'pc') {
    state.hostStatus = await getLocalHostStatus();
  }
}

async function silentCheckUpdate() {
  if (!state.updateSettings.autoCheck) return;
  try {
    state.updateResult = await checkForUpdates({
      repo: state.updateSettings.repo,
      channel: state.updateSettings.channel,
      cnAccel: state.updateSettings.cnAccel,
      customMirror: state.updateSettings.customMirror,
      currentVersion: state.appVersion,
      platform: state.platform,
    });
  } catch {}
}

onMounted(async () => {
  await initAppMeta();
  void refreshHostStatus();
  void silentCheckUpdate();
  if ('serviceWorker' in navigator && state.platform === 'web') {
    navigator.serviceWorker.register('./sw.js').catch(() => {});
  }
});

onBeforeUnmount(() => {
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
    v-else
    @connect-device="onConnectDevice"
    @wol-device="onWOLDevice"
    @switch-server="onSwitchServer"
    @logout="onLogout"
  />

  <div v-if="state.toastMessage" class="toast">{{ state.toastMessage }}</div>
</template>
