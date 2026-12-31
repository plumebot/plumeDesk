<script setup lang="ts">
import { ref, computed } from 'vue';
import { Copy, Sun, Moon, Minus, Square, X, ArrowLeft } from 'lucide-vue-next';
import { state, activeServer, setServerToken, toggleTheme, toast } from '@/stores/app';
import { changePassword, prepareTOTP, confirmTOTP } from '@/core/api';
import { generateQRSvg } from '@/core/qrcode';
import { minimizeWindow, toggleMaximizeWindow, quitApp, copyToClipboard } from '@/bridge/native';

const emit = defineEmits<{
  (e: 'done'): void;
  (e: 'back-to-login'): void;
}>();

const step = ref<1 | 2>(1);
const curPw = ref(state.loginPasswordCache || 'mypassword');
const newPw = ref('');
const newPw2 = ref('');
const err = ref('');
const loading = ref(false);

const totpSecret = ref('');
const totpUri = ref('');
const totpCode = ref('');
const totpPrepError = ref('');
const recoveryCodes = ref<string[]>([]);

const qrSvg = computed(() => {
  if (!totpUri.value) return '';
  try {
    return generateQRSvg(totpUri.value);
  } catch {
    return '';
  }
});

const pwStrength = computed(() => {
  const v = newPw.value;
  let s = 0;
  if (v.length >= 8) s += 30;
  if (/[A-Z]/.test(v) && /[a-z]/.test(v)) s += 25;
  if (/\d/.test(v)) s += 20;
  if (/[^A-Za-z0-9]/.test(v)) s += 25;
  return s;
});

async function loadTotpSetup() {
  totpPrepError.value = '';
  try {
    const prep = await prepareTOTP(activeServer.value.url, state.token);
    totpSecret.value = prep.secret;
    totpUri.value = prep.otpauth_uri;
  } catch (e) {
    totpPrepError.value = e instanceof Error ? e.message : '生成二次验证二维码失败，请重试';
  }
}

async function submitPassword() {
  err.value = '';
  if (newPw.value === 'mypassword') {
    err.value = '禁止继续使用默认密码 mypassword';
    return;
  }
  if (newPw.value.length < 8) {
    err.value = '新密码长度至少 8 位';
    return;
  }
  if (newPw.value !== newPw2.value) {
    err.value = '两次输入的密码不一致';
    return;
  }
  loading.value = true;
  try {
    const res = await changePassword(activeServer.value.url, state.token, curPw.value, newPw.value);
    state.token = res.token;
    state.tokenScope = 'full';
    state.mustChangePassword = false;
    state.hostToken = res.host_token || state.hostToken;
    state.loginPasswordCache = '';
    setServerToken(activeServer.value.id, res.token);
    step.value = 2;
  } catch (e) {
    err.value = e instanceof Error ? e.message : '修改密码失败';
    loading.value = false;
    return;
  }
  await loadTotpSetup();
  loading.value = false;
}

async function copySecret() {
  const ok = await copyToClipboard(totpSecret.value);
  toast(ok ? '已复制 Base32 密钥' : '请手动复制密钥');
}

async function enable2FA() {
  err.value = '';
  const code = totpCode.value.trim();
  if (!/^\d{6}$/.test(code)) {
    err.value = '请输入 6 位数字动态验证码';
    return;
  }
  loading.value = true;
  try {
    const res = await confirmTOTP(activeServer.value.url, state.token, code);
    state.totpEnabled = true;
    recoveryCodes.value = res.recovery_codes;
    state.recoveryRemaining = res.recovery_codes.length;
    toast('二次验证已开启，请保存恢复码');
  } catch (e) {
    err.value = e instanceof Error ? e.message : '验证码错误';
  } finally {
    loading.value = false;
  }
}
</script>

<template>
  <div class="onboard-root cad-bg">
    <header class="onboard-topbar" :style="state.platform === 'pc' ? '--wails-draggable:drag' : ''">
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

    <div class="onboard-center">
      <div class="onboard-card mech-box">
      <div class="sec-head">
        <span class="num">INIT</span>
        <span>// SECURITY ONBOARDING</span>
        <span class="rule"></span>
        <span class="diamond"></span>
      </div>
      <h2 class="title">首次登录安全初始化</h2>
      <p class="sub">服务器 <b>{{ state.serverName }}</b> · 检测到默认密码状态，请先完成安全配置。</p>

      <div class="steps mono">
        <div class="step-item" :class="{ active: step === 1, done: step > 1 }">
          <span class="step-num">1</span><span>重设密码</span>
        </div>
        <div class="step-item" :class="{ active: step === 2 }">
          <span class="step-num">2</span><span>开启 2FA（可选）</span>
        </div>
      </div>

      <form v-if="step === 1" @submit.prevent="submitPassword">
        <div class="field">
          <label>当前初始密码</label>
          <input v-model="curPw" class="input mono" type="password" required />
        </div>
        <div class="field">
          <label>新管理员密码（至少 8 位）</label>
          <input v-model="newPw" class="input" type="password" placeholder="字母 + 数字 + 符号更安全" required />
          <div class="strength-bar"><div class="strength-fill" :style="{ width: `${pwStrength}%` }"></div></div>
        </div>
        <div class="field">
          <label>确认新密码</label>
          <input v-model="newPw2" class="input" type="password" required />
        </div>
        <p v-if="err" class="err-text">{{ err }}</p>
        <button class="btn primary full" type="submit" :disabled="loading">
          {{ loading ? '保存中...' : '确认修改并进入下一步' }}
        </button>
        <button class="btn ghost sm full" style="margin-top:8px;" type="button" @click="emit('back-to-login')">
          <ArrowLeft :size="13" /> 返回登录 / 切换服务器
        </button>
      </form>

      <div v-else>
        <template v-if="recoveryCodes.length === 0">
          <div v-if="totpPrepError" class="err-text" style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
            <span>{{ totpPrepError }}</span>
            <button class="btn ghost sm" type="button" @click="loadTotpSetup">重试</button>
          </div>
          <div v-else class="qr-wrap">
            <div class="qr-box" v-html="qrSvg"></div>
            <div class="qr-meta">
              <div style="font-size:12.5px;font-weight:700;">扫码绑定 TOTP 验证器</div>
              <div style="font-size:11px;color:var(--ink-2);margin-top:4px;">支持 Google / Microsoft Authenticator</div>
              <div class="secret-box mono">{{ totpSecret }}</div>
              <button class="btn ghost sm" style="margin-top:8px;" type="button" @click="copySecret">
                <Copy :size="12" /> 复制密钥
              </button>
            </div>
          </div>

          <div class="field">
            <label>输入 6 位动态验证码以激活</label>
            <input v-model="totpCode" class="input mono" inputmode="numeric" maxlength="6" placeholder="000000" />
          </div>
          <p v-if="err" class="err-text">{{ err }}</p>
          <div style="display:flex;gap:8px;">
            <button class="btn secondary" style="flex:1;" type="button" @click="emit('done')">暂不开启，进入主页</button>
            <button class="btn primary" style="flex:1.4;" type="button" :disabled="loading" @click="enable2FA">
              {{ loading ? '验证中...' : '验证并开启 2FA' }}
            </button>
          </div>
        </template>

        <template v-else>
          <p style="font-size:12.5px;margin-bottom:8px;">
            二次验证已激活！请妥善保存以下 <b>8 组一次性恢复码</b>（手机丢失时可用于登录）：
          </p>
          <div class="recovery-grid mono">
            <span v-for="c in recoveryCodes" :key="c">{{ c }}</span>
          </div>
          <button class="btn primary full" type="button" @click="emit('done')">我已保存恢复码，进入控制台</button>
        </template>
      </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.onboard-root {
  height: 100%;
  width: 100%;
  display: flex;
  flex-direction: column;
}
.onboard-topbar {
  height: 48px;
  padding: 0 20px;
  border-bottom: 1px solid var(--line);
  background: var(--bg-1);
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-shrink: 0;
}
.brand { display: flex; align-items: center; gap: 9px; font-weight: 700; font-size: 13px; letter-spacing: 0.18em; }
.logo-svg { width: 20px; height: 20px; }
.tb-right { display: flex; align-items: center; gap: 8px; }
.win-btns { display: flex; gap: 2px; margin-left: 4px; }
.close-btn:hover { background: var(--primary-bg); color: var(--primary-fg); }
.onboard-center {
  flex: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
  overflow-y: auto;
}
.onboard-card {
  width: min(500px, 100%);
  background: var(--bg-1);
  border: 1px solid var(--line-strong);
  border-radius: 4px;
  box-shadow: var(--shadow);
  padding: 24px;
}
.title { font-size: 17px; font-weight: 700; letter-spacing: 0.05em; }
.sub { font-size: 12px; color: var(--ink-2); margin-top: 4px; }
.steps { display: flex; gap: 12px; margin: 16px 0 18px; padding-bottom: 12px; border-bottom: 1px solid var(--line); }
.step-item { flex: 1; display: flex; align-items: center; gap: 7px; font-size: 11.5px; color: var(--ink-3); }
.step-num { width: 20px; height: 20px; border: 1px solid var(--line-strong); border-radius: 2px; display: grid; place-items: center; font-size: 10.5px; font-weight: 700; }
.step-item.active { color: var(--ink-1); font-weight: 700; }
.step-item.active .step-num { background: var(--primary-bg); color: var(--primary-fg); border-color: var(--primary-bg); }
.step-item.done .step-num { background: var(--bg-3); color: var(--ink-1); }
.strength-bar { height: 3px; background: var(--bg-3); margin-top: 6px; }
.strength-fill { height: 100%; background: var(--ink-1); transition: width 0.2s; }
.qr-wrap { display: flex; gap: 14px; align-items: center; background: var(--bg-0); border: 1px solid var(--line); padding: 12px; margin-bottom: 14px; }
.qr-box { width: 140px; height: 140px; background: #fff; padding: 6px; border: 1px solid var(--line-strong); flex-shrink: 0; }
.qr-box :deep(svg) { width: 100%; height: 100%; display: block; }
.qr-meta { flex: 1; min-width: 0; }
.secret-box { margin-top: 6px; padding: 6px 8px; border: 1px solid var(--line-strong); background: var(--bg-1); font-size: 11px; word-break: break-all; }
.recovery-grid { display: grid; grid-template-columns: repeat(2, 1fr); gap: 6px; margin: 12px 0 16px; }
.recovery-grid span { border: 1px solid var(--line-strong); background: var(--bg-0); padding: 6px 8px; text-align: center; font-size: 12px; }
</style>
