<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue';
import { Download, RefreshCw, Server, Loader2, PackageCheck } from 'lucide-vue-next';
import {
  state,
  isAppUpdating,
  activeServer,
  toggleTheme,
  persistPrefs,
  persistUpdateSettings,
  toast,
} from '@/stores/app';
import {
  fetchServerInfo,
  getServerUpdateStatus,
  checkServerUpdate,
  applyServerUpdate,
  type ServerUpdateStatus,
} from '@/core/api';
import { checkForUpdates } from '@/core/updater';
import {
  applyUpdate,
  clearDownloadedUpdateAPK,
  setUpdateTargetVersion,
  hasDownloadedUpdateAPK,
  installDownloadedUpdateAPK,
  getAutoStart,
  setAutoStart,
  getLocalPrivacyConfig,
  setLocalPrivacyConfig,
  saveLocalPrivacyImage,
  clearLocalPrivacyImage,
  extractErrorMessage,
  type LocalPrivacyConfig,
} from '@/bridge/native';
import { compressImageFileToBase64 } from '@/core/image_util';

const emit = defineEmits<{
  (e: 'switch-server'): void;
}>();

const autoStartEnabled = ref(false);
const localPrivacy = ref<LocalPrivacyConfig>({ mode: 'black', fit: 'cover', hasImage: false });
const privacyBusy = ref(false);
const updProgress = computed(() => state.updateProgress);
const updating = isAppUpdating;
const cachedApkReady = ref(false);

function refreshCachedApkStatus() {
  if (state.platform !== 'android') {
    cachedApkReady.value = false;
    return;
  }
  if (state.updateResult && !state.updateResult.hasUpdate) {
    cachedApkReady.value = false;
    clearDownloadedUpdateAPK();
    if (updProgress.value && ['need_permission', 'ready_to_install', 'done'].includes(updProgress.value.stage)) {
      state.updateProgress = null;
    }
    return;
  }
  const sha = state.updateResult?.hasUpdate ? state.updateResult?.asset?.sha256 || '' : '';
  cachedApkReady.value = Boolean(sha) && hasDownloadedUpdateAPK(sha);
}

const canInstallApk = computed(
  () =>
    state.platform === 'android' &&
    !updating.value &&
    Boolean(state.updateResult?.hasUpdate) &&
    (cachedApkReady.value || ['need_permission', 'ready_to_install'].includes(updProgress.value?.stage || '')),
);

const stageLabelMap: Record<string, string> = {
  downloading: '下载中',
  verifying: '校验中',
  applying: '安装中',
  need_permission: '待授权',
  ready_to_install: '可安装',
  done: '已完成',
  error: '失败',
  running: '更新中',
  restarting: '重启中',
};

function stageBadge(stage?: string): string {
  return (stage && stageLabelMap[stage]) || '处理中';
}

// Remote server self-update state
const srvUpdStatus = ref<ServerUpdateStatus | null>(null);
const srvUpdChecking = ref(false);
const srvUpdError = ref('');
const srvUpdBusy = computed(() =>
  Boolean(srvUpdStatus.value && ['running', 'restarting'].includes(srvUpdStatus.value.state)),
);
let srvPollTimer: ReturnType<typeof setTimeout> | null = null;
let srvPollCancelled = true;
let srvPollInFlight = false;

function stopServerPoll() {
  srvPollCancelled = true;
  if (srvPollTimer) {
    clearTimeout(srvPollTimer);
    srvPollTimer = null;
  }
}

async function loadServerUpdateStatus() {
  if (!state.token) return;
  try {
    srvUpdStatus.value = await getServerUpdateStatus(activeServer.value.url, state.token);
    if (srvUpdStatus.value.current_version) {
      state.serverVersion = srvUpdStatus.value.current_version;
    }
    if (srvUpdStatus.value.state === 'running' || srvUpdStatus.value.state === 'restarting') {
      startServerUpdatePolling(srvUpdStatus.value.latest_version || '');
    }
  } catch {}
}

async function doCheckServerUpdate() {
  if (!state.token) {
    toast('请先登录服务器');
    return;
  }
  srvUpdChecking.value = true;
  srvUpdError.value = '';
  try {
    const res = await checkServerUpdate(activeServer.value.url, state.token, {
      repo: state.updateSettings.repo,
      channel: state.updateSettings.channel,
      cn_accel: state.updateSettings.cnAccel,
      custom_mirror: state.updateSettings.customMirror,
    });
    srvUpdStatus.value = res;
    if (res.current_version) state.serverVersion = res.current_version;
    toast(res.has_update ? `服务端发现新版本 ${res.latest_version}` : `服务端已是最新版本 (${res.current_version})`);
  } catch (e) {
    srvUpdError.value = extractErrorMessage(e, '检查服务端更新失败');
    toast(srvUpdError.value);
  } finally {
    srvUpdChecking.value = false;
  }
}

function startServerUpdatePolling(targetVer: string) {
  stopServerPoll();
  srvPollCancelled = false;
  let restartStartedAt = 0;

  const scheduleNext = () => {
    if (srvPollCancelled) return;
    srvPollTimer = setTimeout(() => {
      void pollOnce();
    }, 2000);
  };

  const pollOnce = async () => {
    srvPollTimer = null;
    if (srvPollCancelled || srvPollInFlight) return;
    srvPollInFlight = true;
    try {
      if (restartStartedAt > 0) {
        if (Date.now() - restartStartedAt > 45000) {
          stopServerPoll();
          srvUpdError.value = '等待服务端重启超时，请检查服务端日志';
          return;
        }
        try {
          const info = await fetchServerInfo(activeServer.value.url);
          if (srvPollCancelled) return;
          if (info?.version) {
            state.serverVersion = info.version;
            stopServerPoll();
            srvUpdStatus.value = {
              ...(srvUpdStatus.value || {
                state: 'done',
                percent: 100,
                current_version: info.version,
                has_update: false,
                in_docker: false,
                can_auto_restart: true,
                goos: '',
                goarch: '',
                updated_at: Math.floor(Date.now() / 1000),
              }),
              state: 'done',
              percent: 100,
              current_version: info.version,
              has_update: false,
              message: `服务端已重启并升级至 ${info.version}`,
            };
            toast(`服务端已升级至 ${info.version}`);
            return;
          }
        } catch {}
        scheduleNext();
        return;
      }

      try {
        const st = await getServerUpdateStatus(activeServer.value.url, state.token);
        if (srvPollCancelled) return;
        srvUpdStatus.value = st;
        if (st.state === 'restarting') {
          restartStartedAt = Date.now();
        } else if (st.state === 'done' || st.state === 'error') {
          stopServerPoll();
          if (st.state === 'done') toast(st.message || `服务端已更新至 ${targetVer || st.latest_version}`);
          if (st.state === 'error') srvUpdError.value = st.message || '服务端更新失败';
          return;
        }
      } catch {
        if (srvPollCancelled) return;
        // Request failure during apply likely means systemd is already restarting the server.
        if (srvUpdStatus.value && srvUpdStatus.value.percent >= 90) {
          restartStartedAt = Date.now();
          srvUpdStatus.value = {
            ...srvUpdStatus.value,
            state: 'restarting',
            percent: 98,
            message: '正在等待服务端重启恢复...',
          };
        }
      }
      scheduleNext();
    } finally {
      srvPollInFlight = false;
    }
  };

  scheduleNext();
}

async function doApplyServerUpdate() {
  if (srvUpdBusy.value) return;
  const targetVer = srvUpdStatus.value?.latest_version || '';
  if (!confirm(`确定远程更新服务端至 ${targetVer || '最新版本'} 吗？\n更新期间远控连接将短暂断开。`)) return;
  srvUpdError.value = '';
  try {
    const res = await applyServerUpdate(activeServer.value.url, state.token, {
      repo: state.updateSettings.repo,
      channel: state.updateSettings.channel,
      cn_accel: state.updateSettings.cnAccel,
      custom_mirror: state.updateSettings.customMirror,
    });
    srvUpdStatus.value = res;
    startServerUpdatePolling(targetVer);
  } catch (e) {
    srvUpdError.value = extractErrorMessage(e, '触发服务端更新失败');
    toast(srvUpdError.value);
  }
}

async function doCheckUpdate() {
  state.updateChecking = true;
  state.updateError = '';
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
    toast(res.hasUpdate ? `发现新版本 ${res.latestVersion}` : `当前已是最新版本 (${res.currentVersion})`);
  } catch (e) {
    state.updateError = e instanceof Error ? e.message : '检查更新失败';
    toast(state.updateError);
  } finally {
    state.updateChecking = false;
  }
}

function doInstallDownloadedApk() {
  if (updating.value) return;
  const sha = state.updateResult?.asset?.sha256 || '';
  const ok = installDownloadedUpdateAPK(sha);
  if (!ok) {
    void doApplyUpdate();
  }
}

async function doApplyUpdate() {
  if (updating.value) return;
  const res = state.updateResult;
  if (!res?.resolvedUrl) {
    toast('未找到当前平台的更新包地址');
    return;
  }
  state.updateProgress = { stage: 'downloading', percent: 0, message: '准备下载...' };
  setUpdateTargetVersion(res.latestVersion || '');
  try {
    await applyUpdate(res.candidateUrls || res.resolvedUrl, res.asset?.sha256 || '', (evt) => {
      state.updateProgress = evt;
      if (evt.stage === 'error') toast(evt.message);
    });
  } catch (e) {
    state.updateProgress = { stage: 'error', percent: 0, message: extractErrorMessage(e, '更新失败') };
  }
}

async function togglePCAutoStart(ev: Event) {
  const input = ev.target as HTMLInputElement;
  const checked = input.checked;
  const ok = await setAutoStart(checked);
  autoStartEnabled.value = ok;
  input.checked = ok;
  if (checked && !ok) {
    toast('开启开机自启失败');
  } else {
    toast(ok ? '已开启开机自启' : '已关闭开机自启');
  }
}

function onResumeCheckApk() {
  if (!document.hidden) {
    refreshCachedApkStatus();
  }
}

watch(
  () => [state.updateResult?.asset?.sha256, state.updateProgress?.stage],
  () => {
    refreshCachedApkStatus();
  },
);

async function updateLocalPrivacyMode(mode: 'black' | 'brand' | 'image') {
  if (privacyBusy.value) return;
  if (mode === 'image' && !localPrivacy.value.hasImage) {
    toast('请先选择一张自定义图片');
    return;
  }
  privacyBusy.value = true;
  try {
    const res = await setLocalPrivacyConfig(mode, localPrivacy.value.fit);
    if (res) {
      localPrivacy.value = res;
      toast('已保存本机隐私屏显示设置');
    }
  } catch (e) {
    toast(extractErrorMessage(e, '保存隐私屏设置失败'));
  } finally {
    privacyBusy.value = false;
  }
}

async function updateLocalPrivacyFit(fit: 'cover' | 'contain' | 'center') {
  if (privacyBusy.value) return;
  privacyBusy.value = true;
  try {
    const res = await setLocalPrivacyConfig(localPrivacy.value.mode, fit);
    if (res) {
      localPrivacy.value = res;
      toast('已更新图片显示方式');
    }
  } catch (e) {
    toast(extractErrorMessage(e, '更新显示方式失败'));
  } finally {
    privacyBusy.value = false;
  }
}

async function onPickLocalPrivacyImage(ev: Event) {
  const input = ev.target as HTMLInputElement;
  const file = input.files?.[0];
  input.value = '';
  if (!file) return;
  privacyBusy.value = true;
  try {
    const comp = await compressImageFileToBase64(file, 1920, 0.88);
    const res = await saveLocalPrivacyImage(comp.base64, localPrivacy.value.fit);
    if (res) {
      localPrivacy.value = res;
      toast(`已设置本机隐私屏图片 (${comp.width}×${comp.height})`);
    }
  } catch (e) {
    toast(extractErrorMessage(e, '设置隐私屏图片失败'));
  } finally {
    privacyBusy.value = false;
  }
}

async function onClearLocalPrivacyImage() {
  if (privacyBusy.value) return;
  privacyBusy.value = true;
  try {
    const res = await clearLocalPrivacyImage();
    if (res) {
      localPrivacy.value = res;
      toast('已清除自定义图片，恢复默认黑屏');
    }
  } catch (e) {
    toast(extractErrorMessage(e, '清除隐私屏图片失败'));
  } finally {
    privacyBusy.value = false;
  }
}

onMounted(async () => {
  if (state.platform === 'pc') {
    const [autoSt, privCfg] = await Promise.all([getAutoStart(), getLocalPrivacyConfig()]);
    autoStartEnabled.value = autoSt;
    if (privCfg) localPrivacy.value = privCfg;
  }
  refreshCachedApkStatus();
  window.addEventListener('focus', onResumeCheckApk);
  document.addEventListener('visibilitychange', onResumeCheckApk);
  void loadServerUpdateStatus();
});

onBeforeUnmount(() => {
  window.removeEventListener('focus', onResumeCheckApk);
  document.removeEventListener('visibilitychange', onResumeCheckApk);
  stopServerPoll();
});
</script>

<template>
  <div>
    <div class="sec-head"><span class="num">05</span><span>// SYSTEM &amp; UPDATE</span><span class="rule"></span><span class="diamond"></span></div>

    <div class="panel-grid">
      <div class="card mech-box">
        <h3>外观与默认偏好</h3>
        <div class="setting-row">
          <div>
            <div class="label">界面主题</div>
            <div class="sub">纯净单色明暗双模式</div>
          </div>
          <button class="btn secondary sm mono" type="button" @click="toggleTheme">
            {{ state.theme === 'dark' ? 'DARK // VOID' : 'LIGHT // SEALED' }}
          </button>
        </div>

        <div class="setting-row">
          <div>
            <div class="label">默认场景模式</div>
            <div class="sub">办公省流 / 游戏低延迟</div>
          </div>
          <select v-model="state.prefs.mode" class="select" style="width:130px;" @change="persistPrefs">
            <option value="office">办公省流</option>
            <option value="game">游戏低延迟</option>
          </select>
        </div>

        <div class="setting-row">
          <div>
            <div class="label">默认视频编码</div>
            <div class="sub">H.265 更省带宽</div>
          </div>
          <select v-model="state.prefs.codec" class="select" style="width:130px;" @change="persistPrefs">
            <option value="h264">H.264</option>
            <option value="h265">H.265 / HEVC</option>
          </select>
        </div>

        <div v-if="state.platform === 'pc'" class="setting-row">
          <div>
            <div class="label">开机自动启动客户端</div>
            <div class="sub">Windows 当前用户自启项</div>
          </div>
          <label class="switch">
            <input type="checkbox" :checked="autoStartEnabled" @change="togglePCAutoStart" />
            <span class="slider"></span>
          </label>
        </div>

        <div class="setting-row">
          <div>
            <div class="label">切换 / 管理服务器</div>
            <div class="sub">返回服务器连接列表</div>
          </div>
          <button class="btn ghost sm" type="button" @click="emit('switch-server')">切换服务器</button>
        </div>

        <template v-if="state.platform === 'pc'">
          <div class="setting-row" style="flex-direction:column;align-items:stretch;gap:8px;">
            <div>
              <div class="label">本机隐私屏显示内容（被控端）</div>
              <div class="sub">开启隐私屏后物理屏幕显示的内容；断开连接时会自动锁屏</div>
            </div>
            <div class="chip-group">
              <button class="chip" :class="{ active: localPrivacy.mode === 'black' }" type="button" :disabled="privacyBusy" @click="updateLocalPrivacyMode('black')">默认黑屏</button>
              <button class="chip" :class="{ active: localPrivacy.mode === 'brand' }" type="button" :disabled="privacyBusy" @click="updateLocalPrivacyMode('brand')">官方图标图</button>
              <button class="chip" :class="{ active: localPrivacy.mode === 'image' }" type="button" :disabled="privacyBusy || !localPrivacy.hasImage" @click="updateLocalPrivacyMode('image')">自定义图片</button>
            </div>
            <div style="display:flex;gap:6px;flex-wrap:wrap;align-items:center;">
              <label class="btn secondary sm" style="cursor:pointer;">
                选择图片
                <input type="file" accept="image/*" hidden :disabled="privacyBusy" @change="onPickLocalPrivacyImage" />
              </label>
              <button v-if="localPrivacy.hasImage" class="btn ghost sm" type="button" :disabled="privacyBusy" @click="onClearLocalPrivacyImage">清除图片</button>
              <select
                v-if="localPrivacy.mode === 'image'"
                :value="localPrivacy.fit"
                class="select"
                style="width:120px;padding:4px 8px;font-size:11.5px;"
                @change="updateLocalPrivacyFit(($event.target as HTMLSelectElement).value as 'cover' | 'contain' | 'center')"
              >
                <option value="cover">铺满裁切</option>
                <option value="contain">完整居中</option>
                <option value="center">原尺寸居中</option>
              </select>
            </div>
          </div>
        </template>
      </div>

      <div class="card mech-box">
        <h3>自动软件更新 <span class="tag outline mono">V{{ state.appVersion }}</span></h3>
        <p class="desc">从 GitHub Releases 拉取更新清单与压缩包，校验 SHA-256 后自动升级。</p>

        <div class="setting-row">
          <div>
            <div class="label">国内下载加速（默认开启）</div>
            <div class="sub">自动尝试多个镜像代理，失败兜底直连 GitHub</div>
          </div>
          <label class="switch">
            <input v-model="state.updateSettings.cnAccel" type="checkbox" @change="persistUpdateSettings" />
            <span class="slider"></span>
          </label>
        </div>

        <div class="setting-row">
          <div>
            <div class="label">更新通道</div>
            <div class="sub">正式发布 (Tag) 或滚动构建 (main)</div>
          </div>
          <select v-model="state.updateSettings.channel" class="select" style="width:140px;" @change="persistUpdateSettings">
            <option value="stable">正式版 (Tag)</option>
            <option value="main">开发版 (main)</option>
          </select>
        </div>

        <div class="field" style="margin-top:10px;">
          <label>GitHub 仓库（owner/repo）</label>
          <input v-model="state.updateSettings.repo" class="input mono" @change="persistUpdateSettings" />
        </div>

        <div v-if="state.updateSettings.cnAccel" class="field">
          <label>自定义镜像前缀（可选）</label>
          <input v-model="state.updateSettings.customMirror" class="input mono" placeholder="如 https://gh-proxy.com/" @change="persistUpdateSettings" />
        </div>

        <div style="display:flex;gap:8px;margin-top:6px;flex-wrap:wrap;">
          <button class="btn secondary" type="button" :disabled="state.updateChecking || updating" @click="doCheckUpdate">
            <RefreshCw :size="13" :class="{ spin: state.updateChecking }" />
            {{ state.updateChecking ? '检查中...' : '检查更新' }}
          </button>
          <button
            v-if="canInstallApk"
            class="btn primary"
            type="button"
            :disabled="updating || state.updateChecking"
            @click="doInstallDownloadedApk"
          >
            <PackageCheck :size="13" />
            立即安装
          </button>
          <button
            v-if="state.updateResult?.hasUpdate"
            class="btn"
            :class="canInstallApk ? 'secondary' : 'primary'"
            type="button"
            :disabled="updating || state.updateChecking"
            @click="doApplyUpdate"
          >
            <Loader2 v-if="updating" :size="13" class="spin" />
            <Download v-else :size="13" />
            {{
              updating
                ? `${stageBadge(updProgress?.stage)} ${updProgress?.percent ? `${updProgress.percent}%` : '...'}`
                : canInstallApk
                  ? '重新下载'
                  : `升级至 ${state.updateResult.latestVersion}`
            }}
          </button>
        </div>

        <div v-if="state.updateResult" class="upd-info">
          <div class="mono" style="font-size:11px;color:var(--ink-2);">
            LATEST: <b>{{ state.updateResult.latestVersion }}</b> · SOURCE: {{ state.updateResult.usedMirror }}
          </div>
          <pre v-if="state.updateResult.manifest.notes" class="upd-notes">{{ state.updateResult.manifest.notes }}</pre>
        </div>

        <div v-if="updProgress" class="upd-progress-box">
          <div class="progress-track">
            <div
              class="progress-fill"
              :class="{
                animated: updating && updProgress.percent > 0,
                indeterminate: updating && updProgress.percent <= 0,
              }"
              :style="updating && updProgress.percent <= 0 ? undefined : { width: `${updProgress.percent}%` }"
            ></div>
          </div>
          <div class="mono upd-progress-meta">
            <span class="upd-stage-row">
              <span class="tag mono" :class="updProgress.stage === 'error' ? '' : updProgress.stage === 'done' || updProgress.stage === 'ready_to_install' ? 'solid' : 'outline'">
                {{ stageBadge(updProgress.stage) }}
              </span>
              <span>{{ updProgress.message }}</span>
            </span>
            <span>{{ updating && updProgress.percent <= 0 ? '...' : `${updProgress.percent}%` }}</span>
          </div>
          <p
            v-if="state.platform === 'android' && ['need_permission', 'ready_to_install', 'done'].includes(updProgress.stage)"
            style="margin-top:6px;font-size:11px;color:var(--ink-2);line-height:1.45;"
          >
            提示：若系统提示「与现有应用冲突」，通常是旧版与新版签名证书不同，请先卸载旧版再安装；配置固定签名密钥后后续更新可直接覆盖安装。
          </p>
        </div>
        <p v-if="state.updateError" class="err-text" style="margin-top:10px;">{{ state.updateError }}</p>
      </div>

      <div class="card mech-box">
        <h3>
          <Server :size="14" style="vertical-align:-2px;margin-right:4px;" />
          远程服务端更新
          <span class="tag outline mono">V{{ state.serverVersion || srvUpdStatus?.current_version || 'dev' }}</span>
        </h3>
        <p class="desc">
          通过管理接口远程触发服务端下载、校验 SHA-256 并自动更新（共用上方更新通道与国内加速设置）。
          <template v-if="srvUpdStatus?.in_docker">当前服务端运行在 Docker 容器中，更新后需重启容器。</template>
          <template v-else-if="srvUpdStatus?.can_auto_restart">检测到 systemd 服务，替换后将自动重启。</template>
        </p>

        <div style="display:flex;gap:8px;margin-top:8px;flex-wrap:wrap;">
          <button class="btn secondary" type="button" :disabled="srvUpdChecking || srvUpdBusy" @click="doCheckServerUpdate">
            <RefreshCw :size="13" :class="{ spin: srvUpdChecking }" /> {{ srvUpdChecking ? '检查中...' : '检查服务端更新' }}
          </button>
          <button
            v-if="srvUpdStatus?.has_update"
            class="btn primary"
            type="button"
            :disabled="srvUpdBusy || srvUpdChecking"
            @click="doApplyServerUpdate"
          >
            <Loader2 v-if="srvUpdBusy" :size="13" class="spin" />
            <Download v-else :size="13" />
            {{ srvUpdBusy ? `${stageBadge(srvUpdStatus?.state)} ${srvUpdStatus?.percent ? `${srvUpdStatus.percent}%` : '...'}` : `更新服务端至 ${srvUpdStatus.latest_version}` }}
          </button>
        </div>

        <div v-if="srvUpdStatus && (srvUpdStatus.latest_version || srvUpdStatus.goos)" class="upd-info">
          <div class="mono" style="font-size:11px;color:var(--ink-2);">
            <template v-if="srvUpdStatus.latest_version">LATEST: <b>{{ srvUpdStatus.latest_version }}</b></template>
            <template v-if="srvUpdStatus.used_mirror"> · SOURCE: {{ srvUpdStatus.used_mirror }}</template>
            <template v-if="srvUpdStatus.goos"> · {{ srvUpdStatus.goos }}/{{ srvUpdStatus.goarch }}</template>
          </div>
          <pre v-if="srvUpdStatus.notes" class="upd-notes">{{ srvUpdStatus.notes }}</pre>
        </div>

        <div v-if="srvUpdStatus && srvUpdStatus.state !== 'idle'" class="upd-progress-box">
          <div class="progress-track">
            <div
              class="progress-fill"
              :class="{
                animated: srvUpdBusy && srvUpdStatus.percent > 0,
                indeterminate: srvUpdBusy && srvUpdStatus.percent <= 0,
              }"
              :style="srvUpdBusy && srvUpdStatus.percent <= 0 ? undefined : { width: `${srvUpdStatus.percent}%` }"
            ></div>
          </div>
          <div class="mono upd-progress-meta">
            <span class="upd-stage-row">
              <span class="tag mono" :class="srvUpdStatus.state === 'error' ? '' : srvUpdStatus.state === 'done' ? 'solid' : 'outline'">
                {{ stageBadge(srvUpdStatus.state) }}
              </span>
              <span>{{ srvUpdStatus.message }}</span>
            </span>
            <span>{{ srvUpdBusy && srvUpdStatus.percent <= 0 ? '...' : `${srvUpdStatus.percent}%` }}</span>
          </div>
          <pre v-if="srvUpdStatus.logs?.length" class="upd-notes">{{ srvUpdStatus.logs.join('\n') }}</pre>
        </div>
        <p v-if="srvUpdError" class="err-text" style="margin-top:10px;">{{ srvUpdError }}</p>
      </div>
    </div>
  </div>
</template>

<style scoped>
.panel-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(310px, 1fr)); gap: 16px; }
.upd-info { margin-top: 12px; padding: 10px; border: 1px solid var(--line); background: var(--bg-0); }
.upd-notes { margin-top: 6px; font-size: 11.5px; white-space: pre-wrap; color: var(--ink-2); font-family: inherit; max-height: 120px; overflow-y: auto; }
.upd-progress-box { margin-top: 10px; padding: 9px 10px; border: 1px solid var(--line); background: var(--bg-0); }
.upd-progress-meta { font-size: 11px; color: var(--ink-2); display: flex; justify-content: space-between; align-items: center; gap: 8px; }
.upd-stage-row { display: inline-flex; align-items: center; gap: 6px; min-width: 0; }
.progress-track { height: 7px; background: var(--bg-3); border: 1px solid var(--line); margin-bottom: 6px; overflow: hidden; position: relative; }
.progress-fill { height: 100%; background: var(--ink-1); transition: width 0.25s ease; }
.progress-fill.animated {
  background-image: linear-gradient(
    -45deg,
    rgba(255, 255, 255, 0.22) 25%,
    transparent 25%,
    transparent 50%,
    rgba(255, 255, 255, 0.22) 50%,
    rgba(255, 255, 255, 0.22) 75%,
    transparent 75%,
    transparent
  );
  background-size: 18px 18px;
  animation: stripe-move 0.9s linear infinite;
}
.progress-fill.indeterminate {
  width: 38%;
  position: absolute;
  left: 0;
  animation: indet-slide 1.2s ease-in-out infinite;
}
@keyframes stripe-move {
  from { background-position: 0 0; }
  to { background-position: 18px 0; }
}
@keyframes indet-slide {
  0% { transform: translateX(-110%); }
  100% { transform: translateX(320%); }
}
@keyframes spin {
  to { transform: rotate(360deg); }
}
.spin { animation: spin 0.9s linear infinite; }
</style>
