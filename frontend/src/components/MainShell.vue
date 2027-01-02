<script setup lang="ts">
import { ref, computed, watch, defineAsyncComponent, onMounted, onBeforeUnmount } from 'vue';
import { Monitor, FolderOpen, Shield, Settings, Sun, Moon, Minus, Square, X, Minimize2, Maximize2 } from 'lucide-vue-next';
import { state, activeServer, toggleTheme, persistPrefs, toast, type DeviceInfo } from '@/stores/app';
import { minimizeWindow, toggleMaximizeWindow, setWindowSizeMode, hideToTray, quitApp } from '@/bridge/native';
import { PlumeClient } from '@/core/rtc.js';
import DeviceGrid from './DeviceGrid.vue';
import type FileTransferViewType from './FileTransferView.vue';

const FileTransferView = defineAsyncComponent(() => import('./FileTransferView.vue'));
const SecuritySettingsView = defineAsyncComponent(() => import('./SecuritySettingsView.vue'));
const AppSettingsView = defineAsyncComponent(() => import('./AppSettingsView.vue'));

const props = defineProps<{
  client: InstanceType<typeof PlumeClient>;
}>();

const fileTransferRef = ref<InstanceType<typeof FileTransferViewType> | null>(null);
const filePaneLoaded = ref(state.mainPane === 'files' || state.fileSessionActive);
watch(
  () => [state.mainPane, state.fileSessionActive],
  () => {
    if (state.mainPane === 'files' || state.fileSessionActive) {
      filePaneLoaded.value = true;
    }
  },
);
const windowWidth = ref(typeof window !== 'undefined' ? window.innerWidth : 1180);
const isSmallWindow = computed(() => windowWidth.value <= 700);

function onResize() {
  windowWidth.value = window.innerWidth;
}

function toggleWindowSize() {
  const next = isSmallWindow.value ? 'large' : 'small';
  state.prefs.windowSizeMode = next;
  persistPrefs();
  setWindowSizeMode(next);
}

function handleCloseClick() {
  if (state.hostStatus?.running) {
    hideToTray();
    toast('已最小化到系统托盘，本机被控保持运行');
  } else {
    quitApp();
  }
}

onMounted(() => {
  window.addEventListener('resize', onResize);
});

onBeforeUnmount(() => {
  window.removeEventListener('resize', onResize);
});

const emit = defineEmits<{
  (e: 'connect-device', device: DeviceInfo, force?: boolean): void;
  (e: 'wol-device', device: DeviceInfo): void;
  (e: 'refresh-devices'): void;
  (e: 'switch-server'): void;
  (e: 'logout'): void;
  (e: 'password-changed', newToken: string): void;
}>();

defineExpose({
  handleFileSessionStopped(reason?: string) {
    fileTransferRef.value?.handleSessionStopped(reason);
  },
  handleFileSessionError(msg: string, raw?: { code?: string }): boolean {
    return Boolean(fileTransferRef.value?.handleSessionError(msg, raw));
  },
  disconnectFileSession(notify = true) {
    fileTransferRef.value?.disconnectSession(notify);
  },
});
</script>

<template>
  <div class="shell-root cad-bg">
    <!-- Titlebar -->
    <header class="topbar" :style="state.platform === 'pc' ? '--wails-draggable:drag' : ''">
      <div class="tb-left" style="--wails-draggable:no-drag">
        <div class="brand mono">
          <svg class="logo-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
            <polygon points="4,4 16,4 12,12 20,12 16,20 4,20 8,12" />
          </svg>
          <span class="hide-mobile">PLUMEDESK</span>
        </div>
        <button class="server-pill mono" type="button" @click="emit('switch-server')">
          <span class="st-dot" :class="state.wsState === 'open' ? 'online' : state.wsState === 'reconnecting' ? 'busy' : 'offline'"></span>
          <span class="server-pill-name">{{ state.serverName }}</span>
          <span v-if="activeServer?.lastRttMs" class="tag outline hide-mobile">{{ activeServer.lastRttMs }}MS</span>
        </button>
      </div>

      <div class="tb-right" style="--wails-draggable:no-drag">
        <button
          v-if="state.updateResult?.hasUpdate"
          class="update-btn mono"
          type="button"
          @click="state.mainPane = 'settings'"
        >
          <span class="sq-dot"></span>
          <span>{{ state.updateResult.latestVersion }}</span>
        </button>
        <button class="icon-btn" type="button" title="切换明暗模式" @click="toggleTheme">
          <Sun v-if="state.theme === 'dark'" :size="15" />
          <Moon v-else :size="15" />
        </button>
        <button
          v-if="state.platform === 'pc'"
          class="size-toggle-btn"
          type="button"
          :title="isSmallWindow ? '切换为大窗口' : '切换为小窗口'"
          @click="toggleWindowSize"
        >
          <Maximize2 v-if="isSmallWindow" :size="11" />
          <Minimize2 v-else :size="11" />
        </button>
        <div v-if="state.platform === 'pc'" class="win-btns">
          <button class="icon-btn" type="button" title="最小化" @click="minimizeWindow"><Minus :size="14" /></button>
          <button class="icon-btn" type="button" title="最大化" @click="toggleMaximizeWindow"><Square :size="12" /></button>
          <button class="icon-btn" type="button" :title="state.hostStatus?.running ? '隐藏到托盘（保持被控运行）' : '关闭'" @click="handleCloseClick"><X :size="14" /></button>
        </div>
      </div>
    </header>

    <div class="shell-body">
      <!-- Desktop Sidebar -->
      <aside class="sidebar">
        <button class="nav-item" :class="{ active: state.mainPane === 'devices' }" @click="state.mainPane = 'devices'">
          <Monitor :size="18" /><span>设备</span>
        </button>
        <button class="nav-item" :class="{ active: state.mainPane === 'files' }" @click="state.mainPane = 'files'">
          <span class="nav-ico-wrap">
            <FolderOpen :size="18" />
            <span v-if="state.fileSessionActive" class="nav-dot" :class="{ pulse: state.fileTransferBusy }"></span>
          </span>
          <span>传输</span>
        </button>
        <button class="nav-item" :class="{ active: state.mainPane === 'security' }" @click="state.mainPane = 'security'">
          <Shield :size="18" /><span>安全</span>
        </button>
        <button class="nav-item" :class="{ active: state.mainPane === 'settings' }" @click="state.mainPane = 'settings'">
          <Settings :size="18" /><span>设置</span>
        </button>
        <div style="flex:1;"></div>
        <button class="avatar-sq mono" @click="state.mainPane = 'security'">
          {{ (state.accountName || 'A').slice(0, 2).toUpperCase() }}
        </button>
      </aside>

      <main class="shell-main">
        <DeviceGrid
          v-if="state.mainPane === 'devices'"
          @connect="(d, f) => emit('connect-device', d, f)"
          @wol="(d) => emit('wol-device', d)"
          @refresh="emit('refresh-devices')"
        />
        <KeepAlive>
          <FileTransferView
            v-if="filePaneLoaded"
            ref="fileTransferRef"
            v-show="state.mainPane === 'files'"
            :client="props.client"
          />
        </KeepAlive>
        <SecuritySettingsView
          v-if="state.mainPane === 'security'"
          @logged-out="emit('logout')"
          @password-changed="(t) => emit('password-changed', t)"
        />
        <AppSettingsView v-else-if="state.mainPane === 'settings'" @switch-server="emit('switch-server')" />
      </main>
    </div>

    <!-- Mobile Bottom Tab Bar -->
    <nav class="mobile-tabbar">
      <button class="m-tab" :class="{ active: state.mainPane === 'devices' }" @click="state.mainPane = 'devices'">
        <Monitor :size="16" /><span>设备</span>
      </button>
      <button class="m-tab" :class="{ active: state.mainPane === 'files' }" @click="state.mainPane = 'files'">
        <span class="nav-ico-wrap">
          <FolderOpen :size="16" />
          <span v-if="state.fileSessionActive" class="nav-dot" :class="{ pulse: state.fileTransferBusy }"></span>
        </span>
        <span>传输</span>
      </button>
      <button class="m-tab" :class="{ active: state.mainPane === 'security' }" @click="state.mainPane = 'security'">
        <Shield :size="16" /><span>安全</span>
      </button>
      <button class="m-tab" :class="{ active: state.mainPane === 'settings' }" @click="state.mainPane = 'settings'">
        <Settings :size="16" /><span>设置</span>
      </button>
    </nav>
  </div>
</template>

<style scoped>
.shell-root { height: 100%; width: 100%; display: flex; flex-direction: column; overflow: hidden; }
.topbar {
  height: 44px; background: var(--bg-1); border-bottom: 1px solid var(--line);
  display: flex; align-items: center; justify-content: space-between; padding: 0 12px; flex-shrink: 0;
}
.tb-left, .tb-right { display: flex; align-items: center; gap: 6px; }
.tb-left { min-width: 0; flex: 1; }
.tb-right { flex-shrink: 0; }
.brand { display: flex; align-items: center; gap: 7px; font-weight: 700; font-size: 12.5px; letter-spacing: 0.16em; flex-shrink: 0; }
.logo-svg { width: 19px; height: 19px; }
.server-pill {
  display: inline-flex; align-items: center; gap: 7px; padding: 4px 10px;
  border: 1px solid var(--line); border-radius: 2px; background: var(--bg-2); font-size: 11px; color: var(--ink-2);
  max-width: 100%; min-width: 0; overflow: hidden;
}
.server-pill-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.server-pill:hover { border-color: var(--line-strong); color: var(--ink-1); }
.update-btn {
  display: inline-flex; align-items: center; gap: 6px; padding: 3px 8px;
  border: 1px solid var(--ink-1); border-radius: 2px; font-size: 10.5px; font-weight: 700;
}
.sq-dot { width: 5px; height: 5px; background: var(--ink-1); transform: rotate(45deg); }
.win-btns { display: flex; gap: 2px; margin-left: 2px; }
.size-toggle-btn {
  width: 22px; height: 22px; border-radius: 2px;
  border: 1px solid var(--line); background: var(--bg-2); color: var(--ink-2);
  display: grid; place-items: center; flex-shrink: 0; transition: 0.14s;
}
.size-toggle-btn:hover { background: var(--bg-hover); border-color: var(--line-strong); color: var(--ink-1); }
.nav-ico-wrap { position: relative; display: inline-flex; }
.nav-dot {
  position: absolute; top: -1px; right: -3px; width: 6px; height: 6px;
  border-radius: 50%; background: var(--ink-1); border: 1px solid var(--bg-1);
}
.nav-dot.pulse { animation: nav-pulse 1.1s ease-in-out infinite; }
@keyframes nav-pulse {
  0%, 100% { opacity: 1; transform: scale(1); }
  50% { opacity: 0.45; transform: scale(0.8); }
}

.shell-body { flex: 1; display: flex; min-height: 0; }
.sidebar {
  width: 72px; background: var(--bg-1); border-right: 1px solid var(--line);
  display: flex; flex-direction: column; align-items: center; padding: 12px 6px; gap: 4px; flex-shrink: 0;
}
.nav-item {
  width: 100%; padding: 10px 4px; border-radius: 2px; border: 1px solid transparent;
  display: flex; flex-direction: column; align-items: center; gap: 4px; font-size: 10.5px; color: var(--ink-2);
}
.nav-item:hover { background: var(--bg-2); color: var(--ink-1); }
.nav-item.active { background: var(--bg-0); color: var(--ink-1); border-color: var(--line-strong); font-weight: 700; }
.avatar-sq { width: 32px; height: 32px; border: 1px solid var(--line-strong); background: var(--bg-2); font-size: 11px; font-weight: 700; border-radius: 2px; }
.shell-main { flex: 1; padding: 20px 24px; overflow-y: auto; min-width: 0; }

.mobile-tabbar { display: none; }

@media (max-width: 839px) {
  .sidebar { display: none; }
  .hide-mobile { display: none; }
  .shell-main { padding: 14px; }
  .mobile-tabbar {
    height: 54px; background: var(--bg-1); border-top: 1px solid var(--line);
    display: flex; justify-content: space-around; align-items: center; flex-shrink: 0;
  }
  .m-tab {
    flex: 1; height: 100%; display: flex; flex-direction: column; align-items: center; justify-content: center; gap: 3px;
    font-size: 10.5px; color: var(--ink-3); border-top: 2px solid transparent;
  }
  .m-tab.active { color: var(--ink-1); border-top-color: var(--ink-1); font-weight: 700; }
}
</style>
