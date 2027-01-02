<script setup lang="ts">
import { ref, computed, watch } from 'vue';
import { Power, Edit3, Trash2, RefreshCw } from 'lucide-vue-next';
import { state, activeServer, toast, type DeviceInfo } from '@/stores/app';
import { updateDeviceMeta, deleteOfflineDevice } from '@/core/api';
import {
  getLocalHostStatus,
  startLocalHost,
  stopLocalHost,
  installHostService,
  uninstallHostService,
  extractErrorMessage,
} from '@/bridge/native';

const emit = defineEmits<{
  (e: 'connect', device: DeviceInfo, force?: boolean): void;
  (e: 'wol', device: DeviceInfo): void;
  (e: 'refresh'): void;
}>();

const activeGroup = ref('ALL');
const searchQuery = ref('');

const editingDevice = ref<DeviceInfo | null>(null);
const editNote = ref('');
const editGroup = ref('');

const hostBusy = ref(false);
const refreshing = ref(false);
let refreshTimer: ReturnType<typeof setTimeout> | null = null;

function handleRefresh() {
  if (refreshing.value) return;
  refreshing.value = true;
  emit('refresh');
  toast('正在刷新设备状态...');
  if (refreshTimer) clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => {
    refreshing.value = false;
  }, 900);
}

const wsStatusLabel = computed(() => {
  if (state.wsState === 'open') return '已连接';
  if (state.wsState === 'reconnecting') return '重连中';
  return '未连接';
});

const hostBadgeText = computed(() => {
  if (state.hostStatus?.serviceRunning) return 'SERVICE · SYSTEM';
  if (state.hostStatus?.running) return 'RUNNING · USER';
  return 'STOPPED';
});

const groups = computed(() => {
  const set = new Set<string>();
  for (const d of state.devices) {
    if (d.group) set.add(d.group);
  }
  return ['ALL', 'ONLINE', ...Array.from(set)];
});

watch(groups, (gs) => {
  if (!gs.includes(activeGroup.value)) {
    activeGroup.value = 'ALL';
  }
});

const filteredDevices = computed(() => {
  const q = searchQuery.value.trim().toLowerCase();
  const list = state.devices.filter((d) => {
    if (activeGroup.value === 'ONLINE' && !d.online) return false;
    if (activeGroup.value !== 'ALL' && activeGroup.value !== 'ONLINE' && d.group !== activeGroup.value) return false;
    if (q) {
      const hay = `${d.device_name} ${d.note || ''} ${d.group || ''}`.toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
  return [...list].sort((a, b) => Number(b.online) - Number(a.online));
});

function openEdit(d: DeviceInfo) {
  editingDevice.value = d;
  editNote.value = d.note || '';
  editGroup.value = d.group || '';
}

async function saveEdit() {
  const d = editingDevice.value;
  if (!d) return;
  try {
    await updateDeviceMeta(activeServer.value.url, state.token, {
      device_id: d.device_id,
      mac_address: d.mac_address,
      device_name: d.device_name,
      note: editNote.value.trim(),
      group: editGroup.value.trim(),
    });
    toast('已更新设备备注与分组');
    editingDevice.value = null;
  } catch (e) {
    toast(e instanceof Error ? e.message : '保存失败');
  }
}

async function removeOffline(d: DeviceInfo) {
  if (!confirm(`确定移除离线设备「${d.note || d.device_name}」吗？`)) return;
  try {
    await deleteOfflineDevice(activeServer.value.url, state.token, {
      device_id: d.device_id,
      mac_address: d.mac_address,
      device_name: d.device_name,
    });
    toast('已移除离线设备');
  } catch (e) {
    toast(e instanceof Error ? e.message : '移除失败');
  }
}

async function toggleLocalHost(ev: Event) {
  const input = ev.target as HTMLInputElement;
  const checked = input.checked;
  const prev = Boolean(state.hostStatus?.running);
  hostBusy.value = true;
  try {
    if (checked) {
      const tok = state.hostToken;
      if (!tok) {
        input.checked = prev;
        toast('当前服务器使用哈希 host_token，请先在「安全」页轮换生成凭证');
        return;
      }
      const res = await startLocalHost(
        activeServer.value.url,
        tok,
        '',
        activeServer.value.allowSelfSigned,
      );
      if (res) state.hostStatus = res;
      input.checked = Boolean(state.hostStatus?.running);
      toast('已启动本机被控服务');
    } else {
      const res = await stopLocalHost();
      if (res) state.hostStatus = res;
      input.checked = Boolean(state.hostStatus?.running);
      toast('已停止本机被控服务');
    }
  } catch (e) {
    input.checked = Boolean(state.hostStatus?.running);
    toast(extractErrorMessage(e, '操作本机被控失败'));
  } finally {
    hostBusy.value = false;
  }
}

async function toggleHostService(ev: Event) {
  const input = ev.target as HTMLInputElement;
  const checked = input.checked;
  const prev = Boolean(state.hostStatus?.serviceInstalled);
  hostBusy.value = true;
  try {
    if (checked) {
      const tok = state.hostToken;
      if (!tok) {
        input.checked = prev;
        toast('请先在「安全」页生成被控凭证');
        return;
      }
      const msg = await installHostService(
        activeServer.value.url,
        tok,
        '',
        activeServer.value.allowSelfSigned,
      );
      const st = await getLocalHostStatus();
      if (st) state.hostStatus = st;
      input.checked = Boolean(state.hostStatus?.serviceInstalled);
      toast(msg || '已安装无人值守服务');
    } else {
      const msg = await uninstallHostService();
      const st = await getLocalHostStatus();
      if (st) state.hostStatus = st;
      input.checked = Boolean(state.hostStatus?.serviceInstalled);
      toast(msg || '已卸载无人值守服务');
    }
  } catch (e) {
    const st = await getLocalHostStatus().catch(() => null);
    if (st) state.hostStatus = st;
    input.checked = Boolean(state.hostStatus?.serviceInstalled);
    toast(extractErrorMessage(e, '服务操作失败'));
  } finally {
    hostBusy.value = false;
  }
}
</script>

<template>
  <div>
    <!-- PC Client integrated host banner -->
    <template v-if="state.platform === 'pc'">
      <div class="sec-head"><span class="num">01</span><span>// LOCAL HOST</span><span class="rule"></span><span class="diamond"></span></div>
      <div class="host-strip mech-box">
        <div class="host-left">
          <div class="host-sq mono">PC</div>
          <div>
            <h3>
              允许远程控制本机
              <span class="tag mono" :class="state.hostStatus?.running ? 'solid' : ''">
                {{ hostBadgeText }}
              </span>
            </h3>
            <p>{{ state.hostStatus?.lastLog || '开启后自动绑定当前服务器凭证（host_token），免命令行启动被控。' }}</p>
            <p v-if="state.hostStatus?.running && !state.hostStatus?.serviceRunning" class="user-mode-hint">
              当前为普通用户模式：锁屏自动解锁、任务管理器及 UAC 窗口控制需开启「无人值守服务」。
            </p>
          </div>
        </div>
        <div class="host-right">
          <label class="toggle-lbl">
            <span>无人值守服务</span>
            <label class="switch">
              <input
                type="checkbox"
                :checked="Boolean(state.hostStatus?.serviceInstalled)"
                :disabled="hostBusy"
                @change="toggleHostService"
              />
              <span class="slider"></span>
            </label>
          </label>
          <label class="toggle-lbl" :title="state.hostStatus?.serviceRunning ? '无人值守服务运行中，无需重复开启用户模式被控' : ''">
            <b style="color:var(--ink-1);">开启被控</b>
            <label class="switch">
              <input
                type="checkbox"
                :checked="Boolean(state.hostStatus?.running)"
                :disabled="hostBusy || Boolean(state.hostStatus?.serviceRunning)"
                @change="toggleLocalHost"
              />
              <span class="slider"></span>
            </label>
          </label>
        </div>
      </div>
    </template>

    <div class="sec-head">
      <span class="num">{{ state.platform === 'pc' ? '02' : '01' }}</span>
      <span>// DEVICES</span>
      <span class="rule"></span>
      <span class="diamond"></span>
    </div>

    <div class="toolbar-row">
      <div class="chip-group">
        <button
          v-for="g in groups"
          :key="g"
          class="chip mono"
          :class="{ active: activeGroup === g }"
          type="button"
          @click="activeGroup = g"
        >
          {{ g === 'ALL' ? `ALL (${state.devices.length})` : g === 'ONLINE' ? `ONLINE (${state.devices.filter(d => d.online).length})` : g }}
        </button>
      </div>
      <div class="toolbar-actions">
        <span class="tag mono ws-chip">
          <span class="st-dot" :class="state.wsState === 'open' ? 'online' : state.wsState === 'reconnecting' ? 'busy' : 'offline'"></span>
          {{ wsStatusLabel }}
        </span>
        <button class="btn secondary sm" type="button" :disabled="refreshing" @click="handleRefresh">
          <RefreshCw :size="13" :class="{ spin: refreshing }" />
          <span>{{ refreshing ? '刷新中' : '刷新' }}</span>
        </button>
        <div class="search-wrap">
          <input v-model="searchQuery" class="input" placeholder="搜索设备名、备注或分组..." />
        </div>
      </div>
    </div>

    <div v-if="filteredDevices.length > 0" class="device-grid">
      <div v-for="d in filteredDevices" :key="d.device_id + (d.mac_address || '')" class="dev-card">
        <div class="dev-head-bar mono">
          <span class="st-mark">
            <span class="st-dot" :class="d.online ? (d.busy ? 'busy' : 'online') : 'offline'"></span>
            {{ d.online ? (d.busy ? 'BUSY' : 'ONLINE') : 'OFFLINE' }}
          </span>
          <div style="display:flex;gap:4px;">
            <span v-if="d.hevc_supported" class="tag outline">HEVC</span>
            <span v-if="d.encoder" class="tag">{{ d.encoder.replace(/\s+MFT.*$/i, '').slice(0, 12) }}</span>
          </div>
        </div>

        <div class="dev-wire" :class="{ offline: !d.online }">
          <div class="mono" style="font-size:10px;color:var(--ink-3);">
            {{ d.group ? `GROUP // ${d.group.toUpperCase()}` : 'NODE // DEFAULT' }}
          </div>
          <div class="dev-res mono">{{ d.width && d.height ? `${d.width}×${d.height}` : 'UNKNOWN' }}</div>
          <div class="mono" style="font-size:10px;color:var(--ink-2);">
            {{ d.mac_address || 'NO MAC' }}
          </div>
        </div>

        <div class="dev-body">
          <div class="dev-title-row">
            <div style="min-width:0;">
              <div class="dev-name">{{ d.note || d.device_name }}</div>
              <div v-if="d.note" class="dev-sub mono">{{ d.device_name }}</div>
            </div>
            <div style="display:flex;gap:2px;">
              <button class="icon-btn" type="button" title="编辑备注与分组" @click="openEdit(d)">
                <Edit3 :size="13" />
              </button>
              <button v-if="!d.online" class="icon-btn" type="button" title="移除离线设备" @click="removeOffline(d)">
                <Trash2 :size="13" />
              </button>
            </div>
          </div>

          <button
            v-if="d.online"
            class="btn primary full"
            type="button"
            @click="emit('connect', d, false)"
          >
            {{ d.busy ? '接管控制' : '进入桌面' }}
          </button>
          <button
            v-else
            class="btn secondary full"
            type="button"
            :disabled="!d.mac_address"
            @click="emit('wol', d)"
          >
            <Power :size="13" /> {{ d.mac_address ? 'WOL 远程唤醒' : '未记录 MAC' }}
          </button>
        </div>
      </div>
    </div>

    <div v-else class="empty-box mech-box">
      <p style="font-weight:600;margin-bottom:6px;">暂无匹配的被控设备</p>
      <p style="font-size:12px;color:var(--ink-2);">
        {{ state.platform === 'pc' ? '可打开上方「开启被控」把本机加入列表，或在目标电脑运行 plume-host.exe。' : '请在目标 Windows 电脑运行 PC 客户端或 plume-host.exe 连接到此服务器。' }}
      </p>
    </div>

    <!-- Edit Meta Modal -->
    <div v-if="editingDevice" class="modal-backdrop" @click.self="editingDevice = null">
      <div class="modal mech-box">
        <div class="modal-head">
          <b class="mono">DEVICE // META</b>
          <button class="icon-btn" type="button" @click="editingDevice = null">×</button>
        </div>
        <div class="field">
          <label>设备备注（跨端同步）</label>
          <input v-model="editNote" class="input" placeholder="如：客厅游戏主机" />
        </div>
        <div class="field">
          <label>分组名称（跨端同步）</label>
          <input v-model="editGroup" class="input" placeholder="如：游戏 / 办公 / 家里" />
        </div>
        <div style="display:flex;gap:8px;justify-content:flex-end;">
          <button class="btn ghost" type="button" @click="editingDevice = null">取消</button>
          <button class="btn primary" type="button" @click="saveEdit">保存</button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.host-strip {
  background: var(--bg-2);
  border: 1px solid var(--line-strong);
  border-radius: 2px;
  padding: 14px 16px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  margin-bottom: 20px;
  flex-wrap: wrap;
}
.host-left { display: flex; align-items: center; gap: 12px; min-width: 0; flex: 1; }
.host-sq { width: 38px; height: 38px; border: 1px solid var(--line-strong); display: grid; place-items: center; font-size: 11px; font-weight: 700; background: var(--bg-0); flex-shrink: 0; }
.host-strip h3 { font-size: 13.5px; font-weight: 700; display: flex; align-items: center; gap: 8px; margin-bottom: 3px; }
.host-strip p { font-size: 11.5px; color: var(--ink-2); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.host-strip .user-mode-hint { margin-top: 3px; color: #f59e0b; white-space: normal; font-size: 11px; }
.host-right { display: flex; align-items: center; gap: 16px; }
.toggle-lbl { display: flex; align-items: center; gap: 8px; font-size: 11.5px; color: var(--ink-2); }

.toolbar-row { display: flex; justify-content: space-between; align-items: center; gap: 10px; margin-bottom: 14px; flex-wrap: wrap; }
.toolbar-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.ws-chip { padding: 4px 8px; font-size: 10.5px; }
.search-wrap { width: 220px; }
@media (max-width: 600px) {
  .toolbar-actions { width: 100%; }
  .search-wrap { flex: 1; min-width: 140px; width: auto; }
}
@keyframes spin { to { transform: rotate(360deg); } }
.spin { animation: spin 0.9s linear infinite; }

.device-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 14px; }
.dev-card { background: var(--bg-2); border: 1px solid var(--line); border-radius: 2px; display: flex; flex-direction: column; transition: border-color 0.14s; }
.dev-card:hover { border-color: var(--line-strong); }
.dev-head-bar { padding: 8px 12px; border-bottom: 1px solid var(--line); background: var(--bg-0); display: flex; justify-content: space-between; align-items: center; }
.dev-wire {
  height: 82px; padding: 10px 12px; display: flex; flex-direction: column; justify-content: space-between;
  border-bottom: 1px solid var(--line);
  background-image: linear-gradient(to right, var(--grid-line) 1px, transparent 1px), linear-gradient(to bottom, var(--grid-line) 1px, transparent 1px);
  background-size: 16px 16px;
}
.dev-wire.offline { opacity: 0.48; }
.dev-res { font-size: 15px; font-weight: 700; letter-spacing: 0.04em; }
.dev-body { padding: 12px; display: flex; flex-direction: column; gap: 10px; }
.dev-title-row { display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; }
.dev-name { font-size: 13.5px; font-weight: 700; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.dev-sub { font-size: 11px; color: var(--ink-3); }
.empty-box { padding: 48px 20px; text-align: center; background: var(--bg-2); border: 1px solid var(--line); border-radius: 2px; }
</style>
