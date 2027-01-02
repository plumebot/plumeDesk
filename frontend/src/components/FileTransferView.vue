<script setup lang="ts">
import { ref, computed, watch, onBeforeUnmount, onMounted } from 'vue';
import {
  Upload,
  ArrowUp,
  RefreshCw,
  Folder,
  File,
  Download,
  X,
  Unplug,
  Loader2,
  Trash2,
} from 'lucide-vue-next';
import { state, toast, type DeviceInfo } from '@/stores/app';
import { PlumeClient } from '@/core/rtc.js';
import { FileTransferClient, formatBytes } from '@/core/file_transfer.js';

interface FileEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size: number;
}

interface FileTask {
  id: string;
  dir: 'up' | 'down';
  name: string;
  done: number;
  total: number;
  speedMBs: number;
  status: 'active' | 'done' | 'error';
  error?: string;
}

const props = defineProps<{
  client: InstanceType<typeof PlumeClient>;
}>();

const selectedDeviceId = ref('');
const connecting = ref(false);
const fileReady = ref(false);
const dropActive = ref(false);
let dragCounter = 0;

const curPath = ref('');
const parentPath = ref('');
const shortcuts = ref<Array<{ name: string; path: string }>>([]);
const entries = ref<FileEntry[]>([]);
const tasks = ref<FileTask[]>([]);
const searchQuery = ref('');

let fileClient: InstanceType<typeof FileTransferClient> | null = null;
let connectTimeout: ReturnType<typeof setTimeout> | null = null;

const sortedDevices = computed(() =>
  [...state.devices].sort((a, b) => Number(b.online) - Number(a.online)),
);

const selectedDevice = computed<DeviceInfo | null>(
  () => state.devices.find((d) => d.device_id === selectedDeviceId.value) || null,
);

const filteredEntries = computed(() => {
  const q = searchQuery.value.trim().toLowerCase();
  if (!q) return entries.value;
  return entries.value.filter((item) => item.name.toLowerCase().includes(q));
});

const activeTaskCount = computed(() => tasks.value.filter((t) => t.status === 'active').length);
const hasFinishedTasks = computed(() => tasks.value.some((t) => t.status !== 'active'));

watch(
  () => [fileReady.value, connecting.value, activeTaskCount.value],
  () => {
    state.fileSessionActive = Boolean(fileReady.value || connecting.value);
    state.fileTransferBusy = activeTaskCount.value > 0;
  },
  { immediate: true },
);

watch(
  () => state.devices,
  (list) => {
    if (!selectedDeviceId.value) return;
    const found = list.find((d) => d.device_id === selectedDeviceId.value);
    if (!found || !found.online) {
      if (connecting.value || fileReady.value) {
        toast('目标设备已离线，文件连接已断开');
        disconnectSession(false);
      }
    }
  },
);

function clearConnectTimeout() {
  if (connectTimeout) {
    clearTimeout(connectTimeout);
    connectTimeout = null;
  }
}

function resetBrowserState() {
  curPath.value = '';
  parentPath.value = '';
  shortcuts.value = [];
  entries.value = [];
  tasks.value = [];
  searchQuery.value = '';
  if (fileClient) {
    fileClient.tasks.clear();
    fileClient.currentDir = '';
  }
}

function disconnectSession(notify = true) {
  clearConnectTimeout();
  const hadSession = connecting.value || fileReady.value || props.client.sessionPurpose === 'file';
  connecting.value = false;
  fileReady.value = false;
  fileClient?.detachChannel();
  if (hadSession) {
    props.client.stopSession(notify);
  }
  state.fileSessionActive = false;
  state.fileTransferBusy = false;
}

function startFileConnection(device: DeviceInfo, force = false) {
  if (!device.online) {
    toast('该设备当前离线');
    return;
  }
  if (device.device_id === selectedDeviceId.value && (fileReady.value || connecting.value)) {
    return;
  }
  if (activeTaskCount.value > 0) {
    if (!confirm('当前有文件传输任务正在进行，切换设备将中断传输，确定继续吗？')) {
      return;
    }
  }
  if (device.busy && !force) {
    if (!confirm(`「${device.note || device.device_name}」正在被其他客户端控制，连接传输将接管当前会话，确定继续吗？`)) {
      return;
    }
    force = true;
  }

  disconnectSession(true);
  resetBrowserState();
  selectedDeviceId.value = device.device_id;
  connecting.value = true;
  state.fileSessionActive = true;

  clearConnectTimeout();
  connectTimeout = setTimeout(() => {
    connectTimeout = null;
    if (connecting.value && !fileReady.value) {
      toast('连接文件通道超时，请重试');
      disconnectSession(true);
    }
  }, 20000);

  props.client.startSession(device.device_id, {
    codec: 'h264',
    purpose: 'file',
    force,
  });
}

function reconnectCurrent() {
  if (!selectedDevice.value) return;
  const target = selectedDevice.value;
  selectedDeviceId.value = '';
  startFileConnection(target, false);
}

function handleSessionStopped(reason?: string) {
  if (!connecting.value && !fileReady.value) return;
  clearConnectTimeout();
  connecting.value = false;
  fileReady.value = false;
  fileClient?.detachChannel();
  state.fileSessionActive = false;
  state.fileTransferBusy = false;
  if (reason) {
    toast(reason);
  }
}

function handleSessionError(msg: string, raw?: { code?: string }): boolean {
  if (!connecting.value && !fileReady.value) return false;
  const isBusy = raw?.code === 'host_busy' || String(msg || '').includes('设备正在被其他客户端控制');
  if (isBusy && selectedDevice.value) {
    clearConnectTimeout();
    if (confirm('该设备正在被其他客户端控制，是否接管当前会话以进行文件传输？')) {
      const target = selectedDevice.value;
      selectedDeviceId.value = '';
      startFileConnection(target, true);
      return true;
    }
    disconnectSession(true);
    return true;
  }
  toast(msg);
  disconnectSession(false);
  return true;
}

function openDir(path: string) {
  if (!fileReady.value) return;
  fileClient?.listDir(path);
}

function onUploadFiles(ev: Event) {
  const input = ev.target as HTMLInputElement;
  if (input.files && input.files.length > 0) {
    void fileClient?.uploadFiles(input.files, curPath.value);
    input.value = '';
  }
}

function onDragEnter() {
  if (!fileReady.value) return;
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
  if (!fileReady.value) {
    toast('请先选择一台在线设备');
    return;
  }
  if (ev.dataTransfer?.files?.length) {
    void fileClient?.uploadFiles(ev.dataTransfer.files, curPath.value);
  }
}

function clearFinishedTasks() {
  if (!fileClient) return;
  for (const [id, t] of fileClient.tasks.entries()) {
    if (t.status !== 'active') {
      fileClient.tasks.delete(id);
    }
  }
  tasks.value = [...fileClient.tasks.values()] as FileTask[];
}

onMounted(() => {
  fileClient = new FileTransferClient({
    onReady(ready: boolean) {
      fileReady.value = ready;
      if (ready) {
        connecting.value = false;
        clearConnectTimeout();
      }
    },
    onList(msg: Record<string, unknown>) {
      if (msg.ok) {
        curPath.value = String(msg.path || '');
        parentPath.value = String(msg.parent || '');
        shortcuts.value = (msg.shortcuts as Array<{ name: string; path: string }>) || [];
        entries.value = (msg.entries as FileEntry[]) || [];
      } else if (msg.error) {
        toast(String(msg.error));
      }
    },
    onTasks(list: FileTask[]) {
      tasks.value = list;
    },
    onToast(m: string) {
      toast(m);
    },
  });

  props.client.h.onFileChannel = (ch: RTCDataChannel | null) => {
    if (ch) {
      fileClient?.attachChannel(ch);
    } else {
      fileClient?.detachChannel();
    }
  };
});

onBeforeUnmount(() => {
  clearConnectTimeout();
  if (props.client.sessionPurpose === 'file' || connecting.value || fileReady.value) {
    props.client.stopSession(true);
  }
  fileClient?.detachChannel();
  props.client.h.onFileChannel = undefined;
  state.fileSessionActive = false;
  state.fileTransferBusy = false;
});

defineExpose({
  handleSessionStopped,
  handleSessionError,
  disconnectSession,
});
</script>

<template>
  <div class="ft-root">
    <div class="sec-head">
      <span class="num">{{ state.platform === 'pc' ? '03' : '02' }}</span>
      <span>// TRANSFER</span>
      <span class="rule"></span>
      <span class="diamond"></span>
    </div>

    <!-- Minimal Machine Selector -->
    <div class="ft-picker mech-box">
      <div class="ft-picker-list">
        <span class="ft-picker-lbl mono">目标</span>
        <template v-if="sortedDevices.length > 0">
          <button
            v-for="d in sortedDevices"
            :key="d.device_id + (d.mac_address || '')"
            type="button"
            class="ft-dev-pill"
            :class="{
              active: selectedDeviceId === d.device_id && (fileReady || connecting),
              offline: !d.online,
            }"
            :disabled="!d.online"
            @click="startFileConnection(d)"
          >
            <span class="st-dot" :class="d.online ? (d.busy ? 'busy' : 'online') : 'offline'"></span>
            <span class="ft-dev-name">{{ d.note || d.device_name }}</span>
            <span v-if="d.online && d.busy" class="ft-dev-busy">占用</span>
          </button>
        </template>
        <span v-else class="ft-empty-inline">暂无设备</span>
      </div>

      <div v-if="selectedDevice" class="ft-picker-actions mono">
        <span v-if="connecting" class="ft-state">
          <Loader2 :size="12" class="spin" /> 连接中
        </span>
        <span v-else-if="fileReady" class="ft-state ok">已连接</span>
        <button v-if="!connecting && !fileReady && selectedDevice.online" class="btn secondary sm" type="button" @click="reconnectCurrent">
          重连
        </button>
        <button v-if="connecting || fileReady" class="btn ghost sm" type="button" title="断开文件连接" @click="disconnectSession(true)">
          <Unplug :size="12" /> 断开
        </button>
      </div>
    </div>

    <!-- File Browser Panel -->
    <div
      class="ft-panel mech-box"
      :class="{ 'is-drop': dropActive }"
      @dragenter.prevent="onDragEnter"
      @dragover.prevent
      @dragleave="onDragLeave"
      @drop="onDropFile"
    >
      <div v-if="dropActive" class="ft-drop-mask mono">松手上传到当前目录</div>

      <template v-if="fileReady">
        <div class="ft-toolbar">
          <label class="btn primary sm" style="cursor:pointer;">
            <Upload :size="13" /> 上传文件
            <input type="file" multiple hidden @change="onUploadFiles" />
          </label>
          <button class="btn secondary sm" type="button" :disabled="!parentPath" @click="openDir(parentPath)">
            <ArrowUp :size="13" /> 上一级
          </button>
          <button class="btn secondary sm" type="button" @click="openDir(curPath)">
            <RefreshCw :size="13" /> 刷新
          </button>
          <input v-model="searchQuery" class="input ft-filter" placeholder="筛选文件名..." />
        </div>

        <div v-if="shortcuts.length > 0" class="chip-group ft-shortcuts">
          <button
            v-for="sc in shortcuts"
            :key="sc.path"
            type="button"
            class="chip mono ft-sc-chip"
            :class="{ active: curPath === sc.path }"
            @click="openDir(sc.path)"
          >
            {{ sc.name }}
          </button>
        </div>

        <input :value="curPath" readonly class="input mono ft-path" />

        <div class="ft-list">
          <div
            v-for="item in filteredEntries"
            :key="item.path"
            class="ft-row"
            :class="{ dir: item.is_dir }"
            @click="item.is_dir ? openDir(item.path) : undefined"
          >
            <div class="ft-row-left">
              <Folder v-if="item.is_dir" :size="14" class="ft-ico" />
              <File v-else :size="14" class="ft-ico muted" />
              <span class="ft-row-name">{{ item.name }}</span>
            </div>
            <button
              v-if="!item.is_dir"
              class="btn ghost sm ft-dl-btn mono"
              type="button"
              @click.stop="fileClient?.downloadFile(item.path)"
            >
              <span>{{ formatBytes(item.size) }}</span>
              <Download :size="12" />
            </button>
          </div>
          <div v-if="filteredEntries.length === 0" class="ft-list-empty">
            {{ searchQuery.trim() ? '无匹配文件' : '当前目录为空，可点击上传或拖拽文件至此' }}
          </div>
        </div>
      </template>

      <div v-else class="ft-placeholder">
        <template v-if="connecting">
          <Loader2 :size="20" class="spin" />
          <span>正在建立文件传输通道...</span>
        </template>
        <template v-else>
          <p class="ft-ph-title">选择上方在线设备即可开始上传 / 下载</p>
          <p class="ft-ph-sub">无需进入远控桌面画面，支持拖拽上传与断点校验</p>
          <button v-if="state.devices.length === 0" class="btn secondary sm" type="button" @click="state.mainPane = 'devices'">
            前往设备列表
          </button>
        </template>
      </div>

      <!-- Transfer Tasks -->
      <div v-if="tasks.length > 0" class="ft-tasks">
        <div class="ft-tasks-head mono">
          <span>传输队列 ({{ activeTaskCount }} 进行中)</span>
          <button v-if="hasFinishedTasks" class="ft-clear-btn" type="button" @click="clearFinishedTasks">
            <Trash2 :size="11" /> 清除已完成
          </button>
        </div>
        <div v-for="t in tasks" :key="t.id" class="ft-task-item">
          <div class="ft-task-top mono">
            <span class="ft-task-name">{{ t.dir === 'up' ? '↑' : '↓' }} {{ t.name }}</span>
            <span class="ft-task-meta">
              <template v-if="t.status === 'done'">已完成</template>
              <template v-else-if="t.status === 'error'">{{ t.error || '失败' }}</template>
              <template v-else>
                {{ Math.round((t.done / Math.max(1, t.total)) * 100) }}%
                <span v-if="t.speedMBs > 0">· {{ t.speedMBs.toFixed(1) }} MB/s</span>
              </template>
            </span>
            <button v-if="t.status === 'active'" class="icon-btn ft-cancel-btn" type="button" title="取消" @click="fileClient?.cancel(t.id)">
              <X :size="12" />
            </button>
          </div>
          <div class="ft-progress-track">
            <div
              class="ft-progress-fill"
              :class="{ err: t.status === 'error', done: t.status === 'done' }"
              :style="{ width: `${t.status === 'done' ? 100 : Math.min(100, Math.round((t.done / Math.max(1, t.total)) * 100))}%` }"
            ></div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.ft-root {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

.ft-picker {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  background: var(--bg-2);
  border: 1px solid var(--line);
  border-radius: 2px;
  margin-bottom: 12px;
  flex-wrap: wrap;
}
.ft-picker-list {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  min-width: 0;
  flex: 1;
}
.ft-picker-lbl {
  font-size: 10.5px;
  color: var(--ink-3);
  margin-right: 2px;
  white-space: nowrap;
}
.ft-dev-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: 2px;
  border: 1px solid var(--line);
  background: var(--bg-0);
  color: var(--ink-1);
  font-size: 12px;
  max-width: 190px;
  transition: border-color 0.14s, background 0.14s;
}
.ft-dev-pill:hover:not(:disabled) {
  border-color: var(--line-strong);
  background: var(--bg-3);
}
.ft-dev-pill.active {
  background: var(--primary-bg);
  color: var(--primary-fg);
  border-color: var(--primary-bg);
  font-weight: 600;
}
.ft-dev-pill.active .st-dot.online,
.ft-dev-pill.active .st-dot.busy {
  background: var(--primary-fg);
  border-color: var(--primary-fg);
  box-shadow: none;
}
.ft-dev-pill.offline {
  opacity: 0.45;
  cursor: not-allowed;
}
.ft-dev-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ft-dev-busy {
  font-size: 10px;
  opacity: 0.7;
  flex-shrink: 0;
}
.ft-empty-inline {
  font-size: 11.5px;
  color: var(--ink-3);
}
.ft-picker-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
.ft-state {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 10.5px;
  color: var(--ink-2);
}
.ft-state.ok {
  color: var(--ink-1);
}

.ft-panel {
  position: relative;
  flex: 1;
  min-height: 280px;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
  background: var(--bg-2);
  border: 1px solid var(--line);
  border-radius: 2px;
}
.ft-panel.is-drop {
  border-color: var(--ink-1);
}
.ft-drop-mask {
  position: absolute;
  inset: 0;
  z-index: 5;
  background: var(--backdrop);
  border: 1px dashed var(--ink-1);
  display: grid;
  place-items: center;
  color: #f4f4f5;
  font-size: 13px;
  pointer-events: none;
}

.ft-toolbar {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}
.ft-filter {
  flex: 1;
  min-width: 120px;
  padding: 5px 8px;
  font-size: 12px;
}
.ft-shortcuts {
  gap: 4px;
}
.ft-sc-chip {
  padding: 3px 8px;
  font-size: 10.5px;
}
.ft-path {
  padding: 6px 8px;
  font-size: 11px;
  color: var(--ink-2);
}

.ft-list {
  flex: 1;
  min-height: 160px;
  overflow-y: auto;
  border: 1px solid var(--line);
  background: var(--bg-0);
  border-radius: 2px;
}
.ft-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 7px 10px;
  border-bottom: 1px solid var(--line);
  font-size: 12.5px;
}
.ft-row:last-child {
  border-bottom: none;
}
.ft-row.dir {
  cursor: pointer;
}
.ft-row:hover {
  background: var(--bg-2);
}
.ft-row-left {
  display: flex;
  align-items: center;
  gap: 7px;
  min-width: 0;
  flex: 1;
}
.ft-ico {
  flex-shrink: 0;
  color: var(--ink-1);
}
.ft-ico.muted {
  color: var(--ink-3);
}
.ft-row-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ft-dl-btn {
  padding: 2px 7px;
  font-size: 10.5px;
  flex-shrink: 0;
}
.ft-list-empty {
  padding: 36px 14px;
  text-align: center;
  font-size: 12px;
  color: var(--ink-3);
}

.ft-placeholder {
  flex: 1;
  min-height: 200px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  text-align: center;
  color: var(--ink-2);
  padding: 20px;
}
.ft-ph-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink-1);
}
.ft-ph-sub {
  font-size: 11.5px;
  color: var(--ink-3);
}

.ft-tasks {
  border-top: 1px solid var(--line);
  padding-top: 8px;
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: 150px;
  overflow-y: auto;
}
.ft-tasks-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 10.5px;
  color: var(--ink-3);
}
.ft-clear-btn {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 10.5px;
  color: var(--ink-2);
}
.ft-clear-btn:hover {
  color: var(--ink-1);
}
.ft-task-item {
  background: var(--bg-0);
  border: 1px solid var(--line);
  border-radius: 2px;
  padding: 5px 8px;
}
.ft-task-top {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
}
.ft-task-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.ft-task-meta {
  color: var(--ink-2);
  font-size: 10.5px;
  white-space: nowrap;
}
.ft-cancel-btn {
  width: 18px;
  height: 18px;
}
.ft-progress-track {
  height: 3px;
  background: var(--bg-3);
  margin-top: 4px;
  overflow: hidden;
}
.ft-progress-fill {
  height: 100%;
  background: var(--ink-1);
  transition: width 0.12s linear;
}
.ft-progress-fill.err {
  opacity: 0.4;
}

@keyframes spin {
  to { transform: rotate(360deg); }
}
.spin {
  animation: spin 0.9s linear infinite;
}
</style>
