<script setup lang="ts">
import { ref, computed, watch } from 'vue';
import { Copy, RotateCw, LogOut } from 'lucide-vue-next';
import { state, activeServer, setServerToken, toast } from '@/stores/app';
import { copyToClipboard, syncTrayContext } from '@/bridge/native';
import {
  changePassword,
  prepareTOTP,
  confirmTOTP,
  disableTOTP,
  rotateHostToken,
  updateServerSettings,
  logout,
} from '@/core/api';
import { generateQRSvg } from '@/core/qrcode';

const emit = defineEmits<{
  (e: 'logged-out'): void;
  (e: 'password-changed', newToken: string): void;
}>();

const curPw = ref('');
const newPw = ref('');
const newPw2 = ref('');
const pwMsg = ref('');
const pwBusy = ref(false);
const totpBusy = ref(false);

const showTotpSetup = ref(false);
const totpSecret = ref('');
const totpUri = ref('');
const totpCode = ref('');
const recoveryCodes = ref<string[]>([]);

const showDisable2FA = ref(false);
const disablePw = ref('');
const disableCode = ref('');
const disableRecovery = ref('');

const srvName = ref(state.serverName);
const accName = ref(state.accountName);
const turnIP = ref(state.turnPublicIP);

watch(
  () => [state.serverName, state.accountName, state.turnPublicIP],
  ([sn, an, tip]) => {
    srvName.value = sn;
    accName.value = an;
    turnIP.value = tip;
  },
);

const qrSvg = computed(() => {
  if (!totpUri.value) return '';
  try {
    return generateQRSvg(totpUri.value);
  } catch {
    return '';
  }
});

async function handleChangePassword() {
  pwMsg.value = '';
  if (newPw.value.length < 8) {
    pwMsg.value = '新密码长度至少为 8 位';
    return;
  }
  if (newPw.value !== newPw2.value) {
    pwMsg.value = '两次输入的新密码不一致';
    return;
  }
  pwBusy.value = true;
  try {
    const res = await changePassword(activeServer.value.url, state.token, curPw.value, newPw.value);
    state.token = res.token;
    state.hostToken = res.host_token || state.hostToken;
    setServerToken(activeServer.value.id, res.token);
    emit('password-changed', res.token);
    curPw.value = '';
    newPw.value = '';
    newPw2.value = '';
    toast('密码已更新，旧会话令牌已全部失效');
  } catch (e) {
    pwMsg.value = e instanceof Error ? e.message : '修改失败';
  } finally {
    pwBusy.value = false;
  }
}

async function startTotpSetup() {
  try {
    const prep = await prepareTOTP(activeServer.value.url, state.token);
    totpSecret.value = prep.secret;
    totpUri.value = prep.otpauth_uri;
    totpCode.value = '';
    recoveryCodes.value = [];
    showTotpSetup.value = true;
  } catch (e) {
    toast(e instanceof Error ? e.message : '生成二维码失败');
  }
}

async function submitTotpEnable() {
  if (totpBusy.value) return;
  totpBusy.value = true;
  try {
    const res = await confirmTOTP(activeServer.value.url, state.token, totpCode.value.trim());
    state.totpEnabled = true;
    recoveryCodes.value = res.recovery_codes;
    state.recoveryRemaining = res.recovery_codes.length;
    showTotpSetup.value = false;
    toast('二次验证已开启，请保存恢复码');
  } catch (e) {
    toast(e instanceof Error ? e.message : '验证码不正确');
  } finally {
    totpBusy.value = false;
  }
}

async function submitTotpDisable() {
  try {
    await disableTOTP(activeServer.value.url, state.token, {
      password: disablePw.value,
      code: disableCode.value.trim(),
      recovery_code: disableRecovery.value.trim(),
    });
    state.totpEnabled = false;
    state.recoveryRemaining = 0;
    showDisable2FA.value = false;
    disablePw.value = '';
    disableCode.value = '';
    disableRecovery.value = '';
    toast('已关闭二次验证');
  } catch (e) {
    toast(e instanceof Error ? e.message : '关闭失败');
  }
}

async function handleRotateHostToken() {
  if (!confirm('轮换后已使用旧凭证的被控端需要重新绑定，确定继续吗？')) return;
  try {
    const res = await rotateHostToken(activeServer.value.url, state.token);
    state.hostToken = res.host_token;
    if (state.platform === 'pc') {
      void syncTrayContext(
        activeServer.value.url,
        res.host_token,
        '',
        Boolean(activeServer.value.allowSelfSigned),
      );
    }
    toast('被控端凭证已轮换');
  } catch (e) {
    toast(e instanceof Error ? e.message : '轮换失败');
  }
}

async function copyText(t: string, label: string) {
  const ok = await copyToClipboard(t);
  toast(ok ? `已复制${label}` : '请手动复制');
}

async function saveServerSettings() {
  try {
    const res = await updateServerSettings(activeServer.value.url, state.token, {
      server_name: srvName.value.trim(),
      account_name: accName.value.trim(),
      turn_public_ip: turnIP.value.trim(),
    });
    state.serverName = res.server_name;
    state.accountName = res.account_name;
    state.turnPublicIP = res.turn_public_ip;
    toast('服务器参数已保存并热生效');
  } catch (e) {
    toast(e instanceof Error ? e.message : '保存失败');
  }
}

async function logoutAll() {
  if (!confirm('确定注销所有设备上的登录会话吗？')) return;
  try {
    await logout(activeServer.value.url, state.token, true);
  } catch {}
  emit('logged-out');
}
</script>

<template>
  <div>
    <div class="sec-head"><span class="num">04</span><span>// SECURITY &amp; SERVER</span><span class="rule"></span><span class="diamond"></span></div>

    <div class="panel-grid">
      <div class="card mech-box">
        <h3>账户密码 <span class="tag outline mono">BCRYPT</span></h3>
        <p class="desc">管理员账户：<b>{{ state.accountName }}</b>。改密后会立即吊销所有旧会话令牌。</p>
        <form @submit.prevent="handleChangePassword">
          <div class="field"><label>当前密码</label><input v-model="curPw" class="input" type="password" required /></div>
          <div class="field"><label>新密码（至少 8 位）</label><input v-model="newPw" class="input" type="password" required /></div>
          <div class="field"><label>确认新密码</label><input v-model="newPw2" class="input" type="password" required /></div>
          <p v-if="pwMsg" class="err-text">{{ pwMsg }}</p>
          <button class="btn primary full" type="submit" :disabled="pwBusy">{{ pwBusy ? '更新中...' : '更新密码' }}</button>
        </form>
      </div>

      <div class="card mech-box">
        <h3>
          二次验证 (2FA / TOTP)
          <span class="tag mono" :class="state.totpEnabled ? 'solid' : 'outline'">
            {{ state.totpEnabled ? 'ON' : 'OFF' }}
          </span>
        </h3>
        <p class="desc">
          {{ state.totpEnabled ? `已启用动态口令保护，剩余恢复码 ${state.recoveryRemaining} 组。` : '绑定 Google / Microsoft Authenticator，提升远控登录安全性。' }}
        </p>

        <template v-if="!state.totpEnabled">
          <button v-if="!showTotpSetup" class="btn secondary full" type="button" @click="startTotpSetup">
            开启二次验证（生成二维码）
          </button>
          <div v-else>
            <div class="qr-wrap">
              <div class="qr-box" v-html="qrSvg"></div>
              <div style="flex:1;min-width:0;">
                <div style="font-size:12px;font-weight:700;">扫码绑定验证器</div>
                <div class="secret-box mono">{{ totpSecret }}</div>
                <button class="btn ghost sm" style="margin-top:6px;" type="button" @click="copyText(totpSecret, '密钥')">
                  <Copy :size="12" /> 复制
                </button>
              </div>
            </div>
            <div style="display:flex;gap:8px;">
              <input v-model="totpCode" class="input mono" maxlength="6" placeholder="6 位动态码" />
              <button class="btn primary" type="button" :disabled="totpBusy" @click="submitTotpEnable">确认</button>
            </div>
          </div>
        </template>

        <template v-else>
          <button v-if="!showDisable2FA" class="btn secondary full" type="button" @click="showDisable2FA = true">
            关闭二次验证
          </button>
          <form v-else @submit.prevent="submitTotpDisable">
            <div class="field"><label>登录密码</label><input v-model="disablePw" class="input" type="password" required /></div>
            <div class="field"><label>6 位动态码（或留空填恢复码）</label><input v-model="disableCode" class="input mono" maxlength="6" /></div>
            <div class="field"><label>恢复码（可选）</label><input v-model="disableRecovery" class="input mono" placeholder="XXXX-XXXX" /></div>
            <div style="display:flex;gap:8px;">
              <button class="btn ghost" type="button" @click="showDisable2FA = false">取消</button>
              <button class="btn primary" type="submit" style="flex:1;">确认关闭</button>
            </div>
          </form>
        </template>

        <div v-if="recoveryCodes.length > 0" style="margin-top:12px;">
          <div style="font-size:11.5px;font-weight:700;margin-bottom:6px;">请保存本次生成的一次性恢复码：</div>
          <div class="recovery-grid mono">
            <span v-for="c in recoveryCodes" :key="c">{{ c }}</span>
          </div>
        </div>
      </div>

      <div class="card mech-box">
        <h3>被控端绑定凭证 <span class="tag outline mono">HOST_TOKEN</span></h3>
        <p class="desc">用于 Windows 被控端连接服务器，与主控密码隔离，PC 客户端会自动读取。</p>
        <div class="secret-box mono" style="margin-bottom:10px;">
          {{ state.hostToken || '（服务端已设为仅哈希校验，点击轮换可生成新凭证）' }}
        </div>
        <div style="display:flex;gap:8px;">
          <button
            class="btn secondary sm"
            type="button"
            :disabled="!state.hostToken"
            @click="copyText(state.hostToken, ' host_token')"
          >
            <Copy :size="12" /> 复制凭证
          </button>
          <button class="btn ghost sm" type="button" @click="handleRotateHostToken">
            <RotateCw :size="12" /> 轮换凭证
          </button>
        </div>
      </div>

      <div class="card mech-box">
        <h3>服务器参数热配置</h3>
        <p class="desc">直接修改并持久化到服务端 config.json。</p>
        <div class="field"><label>服务器名称</label><input v-model="srvName" class="input" /></div>
        <div class="field"><label>管理员显示名</label><input v-model="accName" class="input" /></div>
        <div class="field"><label>TURN 公网 IP（跨网中继）</label><input v-model="turnIP" class="input mono" placeholder="留空仅启用 STUN" /></div>
        <div style="display:flex;gap:8px;justify-content:space-between;align-items:center;">
          <button class="btn primary sm" type="button" @click="saveServerSettings">保存设置</button>
          <button class="btn ghost sm" type="button" @click="logoutAll">
            <LogOut :size="12" /> 退出所有设备
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.panel-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(310px, 1fr)); gap: 16px; }
.qr-wrap { display: flex; gap: 12px; align-items: center; padding: 10px; background: var(--bg-0); border: 1px solid var(--line); margin-bottom: 10px; }
.qr-box { width: 124px; height: 124px; background: #fff; padding: 5px; border: 1px solid var(--line-strong); flex-shrink: 0; }
.qr-box :deep(svg) { width: 100%; height: 100%; display: block; }
.secret-box { padding: 7px 9px; border: 1px solid var(--line-strong); background: var(--bg-0); font-size: 11px; word-break: break-all; }
.recovery-grid { display: grid; grid-template-columns: repeat(2, 1fr); gap: 6px; }
.recovery-grid span { border: 1px solid var(--line); background: var(--bg-0); padding: 4px 6px; text-align: center; font-size: 11.5px; }
</style>
