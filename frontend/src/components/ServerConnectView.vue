<script setup lang="ts">
import { ref, watch, onMounted } from 'vue';
import { Sun, Moon, Plus, Trash2, RefreshCw, Minus, Square, X } from 'lucide-vue-next';
import {
  state,
  activeServer,
  toggleTheme,
  persistServers,
  setServerToken,
  clearSavedToken,
  getSavedToken,
  getCachedDevices,
  toast,
} from '@/stores/app';
import { pingServer, login, getProfile, type APIError } from '@/core/api';
import {
  trustCertHost,
  minimizeWindow,
  toggleMaximizeWindow,
  quitApp,
} from '@/bridge/native';

const emit = defineEmits<{
  (e: 'authenticated', scope: 'onboarding' | 'full'): void;
}>();

const password = ref('');
const totp = ref('');
const recoveryCode = ref('');
const useRecovery = ref(false);
const loading = ref(false);
const probing = ref(false);
const errorText = ref('');

const totpRequired = ref(false);
const mustChangeDetected = ref(false);
const serverStatusText = ref('未探测');
const serverOnline = ref(false);

const showAddServer = ref(false);
const newSrvName = ref('');
const newSrvUrl = ref('');
const newSrvSelfSigned = ref(true);

let probeSeq = 0;

async function probeCurrent(allowAutoResume = false) {
  const srv = activeServer.value;
  if (!srv) return;
  const seq = ++probeSeq;
  probing.value = true;
  errorText.value = '';
  totpRequired.value = false;
  mustChangeDetected.value = false;
  totp.value = '';
  recoveryCode.value = '';
  try {
    if (srv.url) {
      await trustCertHost(srv.url, Boolean(srv.allowSelfSigned));
    }

    const savedTok = getSavedToken(srv.id);
    // Fast-path: optimistically enter main shell immediately on app startup with cached devices.
    if (allowAutoResume && savedTok) {
      const cached = getCachedDevices(srv.id);
      if (cached.length > 0 && state.devices.length === 0) {
        state.devices = cached;
      }
      state.token = savedTok;
      state.tokenScope = 'full';
      emit('authenticated', 'full');

      void Promise.allSettled([pingServer(srv.url), getProfile(srv.url, savedTok)]).then(([pingRes, profRes]) => {
        if (activeServer.value?.id !== srv.id) return;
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
            clearSavedToken(srv.id);
            state.token = '';
            state.view = 'login';
            toast('检测到默认密码状态，请重新登录');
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
            clearSavedToken(srv.id);
            state.token = '';
            state.view = 'login';
          }
        } else {
          const err = profRes.reason as APIError | undefined;
          if (err?.status === 401 || err?.status === 403) {
            clearSavedToken(srv.id);
            state.token = '';
            state.view = 'login';
            toast('登录状态已过期，请重新登录');
          }
        }
      });
      return;
    }

    const { info, rttMs } = await pingServer(srv.url);
    if (seq !== probeSeq || activeServer.value?.id !== srv.id) return;
    srv.lastRttMs = rttMs;
    persistServers();
    serverOnline.value = true;
    serverStatusText.value = `${info.server_name} · ${rttMs}ms`;
    state.serverName = info.server_name;
    state.serverVersion = info.version || '';
    state.accountName = info.account_name;
    state.turnPublicIP = info.turn_public_ip;
    state.turnPort = info.turn_port;
    state.tlsMode = info.tls_mode;
    totpRequired.value = info.totp_required;
    mustChangeDetected.value = info.must_change_password;
  } catch (e) {
    if (seq !== probeSeq || activeServer.value?.id !== srv.id) return;
    serverOnline.value = false;
    serverStatusText.value = '连接失败';
    errorText.value = e instanceof Error ? `无法连接服务器：${e.message}` : '无法连接服务器';
  } finally {
    if (seq === probeSeq) probing.value = false;
  }
}

async function handleLogin() {
  const srv = activeServer.value;
  if (!srv) return;
  loading.value = true;
  errorText.value = '';
  try {
    if (srv.allowSelfSigned && srv.url) {
      await trustCertHost(srv.url, true);
    }
    const res = await login(srv.url, {
      password: password.value,
      totp: useRecovery.value ? '' : totp.value.trim(),
      recovery_code: useRecovery.value ? recoveryCode.value.trim() : '',
    });
    state.token = res.token;
    state.tokenScope = res.scope;
    state.serverName = res.server_name;
    state.accountName = res.account_name;
    state.mustChangePassword = res.must_change_password;
    state.totpEnabled = res.totp_enabled;
    state.suppressAutoLogin = false;

    if (res.scope === 'onboarding') {
      state.loginPasswordCache = password.value;
      clearSavedToken(srv.id);
    } else {
      state.loginPasswordCache = '';
      setServerToken(srv.id, res.token);
      try {
        const prof = await getProfile(srv.url, res.token);
        state.serverVersion = prof.version || state.serverVersion;
        state.hostToken = prof.host_token || '';
        state.recoveryRemaining = prof.recovery_remaining;
      } catch {}
    }
    password.value = '';
    emit('authenticated', res.scope);
  } catch (e) {
    const err = e as APIError;
    if (err.code === 'bad_totp') totpRequired.value = true;
    errorText.value = err.message || '登录失败';
  } finally {
    loading.value = false;
  }
}

function selectServer(id: string) {
  state.activeServerId = id;
  persistServers();
}

function addServer() {
  const url = newSrvUrl.value.trim();
  if (!url) {
    toast('请填写服务器地址');
    return;
  }
  const normalized = /^https?:\/\//i.test(url) ? url : `http://${url}`;
  const id = `srv_${Date.now().toString(36)}`;
  state.servers.push({
    id,
    name: newSrvName.value.trim() || normalized.replace(/^https?:\/\//i, ''),
    url: normalized.replace(/\/+$/, ''),
    allowSelfSigned: newSrvSelfSigned.value,
  });
  state.activeServerId = id;
  persistServers();
  newSrvName.value = '';
  newSrvUrl.value = '';
  showAddServer.value = false;
}

function removeServer(id: string) {
  if (state.servers.length <= 1) {
    toast('至少保留一个服务器配置');
    return;
  }
  state.servers = state.servers.filter((s) => s.id !== id);
  if (state.activeServerId === id) {
    state.activeServerId = state.servers[0].id;
  }
  clearSavedToken(id);
  persistServers();
}

watch(
  () => state.activeServerId,
  () => {
    void probeCurrent(false);
  },
);

onMounted(() => {
  const allowAuto = !state.suppressAutoLogin;
  state.suppressAutoLogin = false;
  void probeCurrent(allowAuto);
});
</script>

<template>
  <div class="login-root cad-bg">
    <header class="login-topbar" :style="state.platform === 'pc' ? '--wails-draggable:drag' : ''">
      <div class="brand mono" style="--wails-draggable:no-drag">
        <svg class="logo-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8">
          <polygon points="4,4 16,4 12,12 20,12 16,20 4,20 8,12" />
        </svg>
        <span>PLUMEDESK</span>
      </div>
      <div class="tb-right" style="--wails-draggable:no-drag">
        <button class="btn ghost sm mono" type="button" @click="toggleTheme">
          <Sun v-if="state.theme === 'dark'" :size="14" />
          <Moon v-else :size="14" />
          <span>{{ state.theme === 'dark' ? 'DARK // VOID' : 'LIGHT // SEALED' }}</span>
        </button>
        <div v-if="state.platform === 'pc'" class="win-btns">
          <button class="icon-btn" type="button" title="最小化" @click="minimizeWindow"><Minus :size="14" /></button>
          <button class="icon-btn" type="button" title="最大化" @click="toggleMaximizeWindow"><Square :size="12" /></button>
          <button class="icon-btn close-btn" type="button" title="关闭" @click="quitApp"><X :size="14" /></button>
        </div>
      </div>
    </header>

    <div class="login-center">
      <div class="login-card mech-box">
        <div class="sec-head">
          <span class="num">01</span>
          <span>// SERVER &amp; AUTH</span>
          <span class="rule"></span>
          <span class="diamond"></span>
        </div>

        <div class="srv-selector">
          <div class="srv-list">
            <div
              v-for="srv in state.servers"
              :key="srv.id"
              class="srv-item"
              :class="{ active: srv.id === state.activeServerId }"
              @click="selectServer(srv.id)"
            >
              <div class="srv-meta">
                <div class="srv-name">{{ srv.name }}</div>
                <div class="srv-url mono">{{ srv.url || '当前同源站点' }}</div>
              </div>
              <div class="srv-right">
                <span v-if="srv.lastRttMs" class="tag outline mono">{{ srv.lastRttMs }}MS</span>
                <button
                  v-if="state.servers.length > 1"
                  class="icon-btn"
                  type="button"
                  title="删除服务器"
                  @click.stop="removeServer(srv.id)"
                >
                  <Trash2 :size="13" />
                </button>
              </div>
            </div>
          </div>

          <div class="srv-actions">
            <button class="btn ghost sm" type="button" @click="showAddServer = !showAddServer">
              <Plus :size="13" /> 添加服务器
            </button>
            <button class="btn ghost sm mono" type="button" :disabled="probing" @click="probeCurrent(false)">
              <RefreshCw :size="13" :class="{ spin: probing }" />
              <span>{{ probing ? '探测中...' : serverStatusText }}</span>
            </button>
          </div>

          <div v-if="showAddServer" class="add-srv-box">
            <div class="field">
              <label>备注名称</label>
              <input v-model="newSrvName" class="input" placeholder="如：家里主力 / 公网 VPS" />
            </div>
            <div class="field">
              <label>服务器地址</label>
              <input v-model="newSrvUrl" class="input mono" placeholder="http://192.168.1.10:8443" />
            </div>
            <div class="setting-row" style="padding:4px 0 10px;">
              <div>
                <div class="label" style="font-size:12px;">允许自签 TLS 证书</div>
              </div>
              <label class="switch">
                <input v-model="newSrvSelfSigned" type="checkbox" />
                <span class="slider"></span>
              </label>
            </div>
            <button class="btn secondary sm full" type="button" @click="addServer">保存并切换</button>
          </div>
        </div>

        <form class="auth-form" @submit.prevent="handleLogin">
          <div class="field">
            <label>访问密码</label>
            <input
              v-model="password"
              class="input mono"
              type="password"
              autocomplete="current-password"
              placeholder="首次默认密码：mypassword"
              required
            />
          </div>

          <div v-if="totpRequired" class="field">
            <div style="display:flex;justify-content:space-between;align-items:center;">
              <label>{{ useRecovery ? '一次性恢复码' : '动态验证码 (TOTP)' }}</label>
              <button
                type="button"
                class="link-btn mono"
                @click="useRecovery = !useRecovery"
              >
                {{ useRecovery ? '改用 6 位动态码' : '使用恢复码' }}
              </button>
            </div>
            <input
              v-if="!useRecovery"
              v-model="totp"
              class="input mono"
              inputmode="numeric"
              maxlength="6"
              placeholder="输入 6 位动态口令"
            />
            <input
              v-else
              v-model="recoveryCode"
              class="input mono"
              maxlength="9"
              placeholder="XXXX-XXXX"
            />
          </div>

          <p v-if="mustChangeDetected" class="hint-bar mono">
            INIT // 检测到默认密码状态，登录后将强制引导重设密码与 2FA 配置
          </p>
          <p v-if="errorText" class="err-text">{{ errorText }}</p>

          <button class="btn primary full" type="submit" :disabled="loading">
            {{ loading ? '验证中...' : '连接并登录控制台' }}
          </button>
        </form>

        <div class="login-foot mono">
          <span class="st-mark">
            <span class="st-dot" :class="serverOnline ? 'online' : 'offline'"></span>
            {{ serverOnline ? 'LINK // ONLINE' : 'LINK // STANDBY' }}
          </span>
          <span>V{{ state.appVersion }}</span>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.login-root {
  height: 100%;
  width: 100%;
  display: flex;
  flex-direction: column;
}
.login-topbar {
  height: 48px;
  padding: 0 20px;
  border-bottom: 1px solid var(--line);
  background: var(--bg-1);
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.brand { display: flex; align-items: center; gap: 9px; font-weight: 700; font-size: 13px; letter-spacing: 0.18em; }
.logo-svg { width: 20px; height: 20px; }
.tb-right { display: flex; align-items: center; gap: 8px; }
.win-btns { display: flex; gap: 2px; margin-left: 4px; }
.close-btn:hover { background: var(--primary-bg); color: var(--primary-fg); }
.login-center {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
  overflow-y: auto;
}
.login-card {
  width: min(440px, 100%);
  background: var(--bg-1);
  border: 1px solid var(--line-strong);
  border-radius: 4px;
  box-shadow: var(--shadow);
  padding: 24px;
}
.srv-selector {
  margin-bottom: 16px;
  padding-bottom: 14px;
  border-bottom: 1px solid var(--line);
}
.srv-list { display: flex; flex-direction: column; gap: 6px; max-height: 150px; overflow-y: auto; margin-bottom: 8px; }
.srv-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 8px 10px;
  border: 1px solid var(--line);
  border-radius: 2px;
  background: var(--bg-2);
  cursor: pointer;
}
.srv-item.active { border-color: var(--ink-1); background: var(--bg-3); }
.srv-name { font-size: 12.5px; font-weight: 600; }
.srv-url { font-size: 11px; color: var(--ink-3); }
.srv-right { display: flex; align-items: center; gap: 6px; }
.srv-actions { display: flex; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
.add-srv-box {
  margin-top: 10px;
  padding: 12px;
  border: 1px solid var(--line-strong);
  background: var(--bg-2);
  border-radius: 2px;
}
.hint-bar {
  font-size: 11px;
  color: var(--ink-2);
  border: 1px solid var(--line-strong);
  background: var(--bg-0);
  padding: 7px 9px;
  margin-bottom: 10px;
  line-height: 1.45;
}
.link-btn { font-size: 11px; color: var(--ink-2); text-decoration: underline; }
.login-foot {
  margin-top: 16px;
  padding-top: 12px;
  border-top: 1px solid var(--line);
  display: flex;
  justify-content: space-between;
  font-size: 11px;
  color: var(--ink-3);
}
.spin { animation: spin 0.9s linear infinite; }
@keyframes spin { from { transform: rotate(0deg); } to { transform: rotate(360deg); } }
</style>
