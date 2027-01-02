<script setup lang="ts">
import { Monitor, FolderOpen, Shield, Settings, Sun, Moon, Minus, Square, X } from 'lucide-vue-next';
import { state, activeServer, toggleTheme, toast, type DeviceInfo } from '@/stores/app';
import { minimizeWindow, toggleMaximizeWindow, hideToTray, quitApp } from '@/bridge/native';

function handleCloseClick() {
  if (state.hostStatus?.running) {
    hideToTray();
    toast('已最小化到系统托盘，本机被控保持运行');
  } else {
    quitApp();
  }
}
import DeviceGrid from './DeviceGrid.vue';
import SecuritySettingsView from './SecuritySettingsView.vue';
import AppSettingsView from './AppSettingsView.vue';

const emit = defineEmits<{
  (e: 'connect-device', device: DeviceInfo, force?: boolean): void;
  (e: 'wol-device', device: DeviceInfo): void;
  (e: 'refresh-devices'): void;
  (e: 'switch-server'): void;
  (e: 'logout'): void;
  (e: 'password-changed', newToken: string): void;
}>();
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
          <span>{{ state.serverName }}</span>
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
          <FolderOpen :size="18" /><span>传输</span>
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
        <div v-else-if="state.mainPane === 'files'">
          <div class="sec-head"><span class="num">03</span><span>// TRANSFER</span><span class="rule"></span><span class="diamond"></span></div>
          <div class="card mech-box">
            <h3>独立文件传输通道 <span class="tag outline mono">16KB CHUNK · SHA-256</span></h3>
            <p class="desc">请在「设备」页连接任意在线 Windows 主机后，在远控界面打开「文件」面板或直接拖拽文件到画面上传。</p>
            <button class="btn primary sm" @click="state.mainPane = 'devices'">前往设备列表</button>
          </div>
        </div>
        <SecuritySettingsView
          v-else-if="state.mainPane === 'security'"
          @logged-out="emit('logout')"
          @password-changed="(t) => emit('password-changed', t)"
        />
        <AppSettingsView v-else @switch-server="emit('switch-server')" />
      </main>
    </div>

    <!-- Mobile Bottom Tab Bar -->
    <nav class="mobile-tabbar">
      <button class="m-tab" :class="{ active: state.mainPane === 'devices' }" @click="state.mainPane = 'devices'">
        <Monitor :size="16" /><span>设备</span>
      </button>
      <button class="m-tab" :class="{ active: state.mainPane === 'files' }" @click="state.mainPane = 'files'">
        <FolderOpen :size="16" /><span>传输</span>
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
.tb-left, .tb-right { display: flex; align-items: center; gap: 8px; }
.brand { display: flex; align-items: center; gap: 7px; font-weight: 700; font-size: 12.5px; letter-spacing: 0.16em; }
.logo-svg { width: 19px; height: 19px; }
.server-pill {
  display: inline-flex; align-items: center; gap: 7px; padding: 4px 10px;
  border: 1px solid var(--line); border-radius: 2px; background: var(--bg-2); font-size: 11px; color: var(--ink-2);
}
.server-pill:hover { border-color: var(--line-strong); color: var(--ink-1); }
.update-btn {
  display: inline-flex; align-items: center; gap: 6px; padding: 3px 8px;
  border: 1px solid var(--ink-1); border-radius: 2px; font-size: 10.5px; font-weight: 700;
}
.sq-dot { width: 5px; height: 5px; background: var(--ink-1); transform: rotate(45deg); }
.win-btns { display: flex; gap: 2px; margin-left: 4px; }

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
