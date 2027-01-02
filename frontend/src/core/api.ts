import { resolveEffectiveServerUrl } from '@/bridge/native';

export interface ServerInfo {
  version: string;
  server_name: string;
  account_name: string;
  totp_required: boolean;
  must_change_password: boolean;
  turn_enabled: boolean;
  turn_public_ip: string;
  turn_port: number;
  tls_mode: string;
}

export interface LoginResp {
  ok: boolean;
  token: string;
  scope: 'onboarding' | 'full';
  expires_at: number;
  must_change_password: boolean;
  totp_enabled: boolean;
  account_name: string;
  server_name: string;
}

export interface ProfileResp {
  ok: boolean;
  scope: 'onboarding' | 'full';
  version: string;
  server_name: string;
  account_name: string;
  must_change_password: boolean;
  totp_enabled: boolean;
  turn_public_ip: string;
  turn_port: number;
  tls_mode: string;
  recovery_remaining: number;
  host_token?: string;
  host_token_hashed?: boolean;
}

export interface TOTPPrepareResp {
  ok: boolean;
  secret: string;
  otpauth_uri: string;
  issuer: string;
  account: string;
}

export interface TOTPConfirmResp {
  ok: boolean;
  totp_enabled: boolean;
  recovery_codes: string[];
}

export interface APIError extends Error {
  status?: number;
  code?: string;
}

export function normalizeBaseUrl(raw?: string): string {
  const s = (raw || '').trim();
  if (!s) {
    if (typeof window !== 'undefined' && window.location?.origin?.startsWith('http')) {
      return window.location.origin.replace(/\/+$/, '');
    }
    return '';
  }
  const wsConverted = s
    .replace(/^wss:\/\//i, 'https://')
    .replace(/^ws:\/\//i, 'http://')
    .replace(/\/ws\/?$/i, '');
  const withScheme = /^https?:\/\//i.test(wsConverted) ? wsConverted : `http://${wsConverted}`;
  return withScheme.replace(/\/+$/, '');
}

const resolvedUrlCache = new Map<string, string>();

async function getEffectiveBaseUrl(baseUrl: string): Promise<{ normalized: string; effective: string }> {
  const normalized = normalizeBaseUrl(baseUrl);
  const cached = resolvedUrlCache.get(normalized);
  if (cached) {
    return { normalized, effective: cached };
  }
  const effective = await resolveEffectiveServerUrl(normalized);
  if (effective) {
    resolvedUrlCache.set(normalized, effective);
  }
  return { normalized, effective: effective || normalized };
}

async function reqJSON<T>(
  baseUrl: string,
  method: string,
  path: string,
  token?: string,
  body?: unknown,
  timeoutMs = 15000,
): Promise<T> {
  const { normalized, effective: effectiveBase } = await getEffectiveBaseUrl(baseUrl);
  const url = `${effectiveBase}${path}`;
  const headers: Record<string, string> = {};
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }
  if (token) {
    headers['Authorization'] = `Bearer ${token}`;
  }
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  let resp: Response;
  try {
    resp = await fetch(url, {
      method,
      headers,
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal: ctrl.signal,
    });
  } catch (err) {
    resolvedUrlCache.delete(normalized);
    if (err instanceof DOMException && err.name === 'AbortError') {
      throw new Error('请求超时，请检查网络连接');
    }
    throw err;
  } finally {
    clearTimeout(timer);
  }
  let data: Record<string, unknown> = {};
  try {
    data = (await resp.json()) as Record<string, unknown>;
  } catch {
    data = {};
  }
  if (!resp.ok) {
    const err = new Error(String(data.message || `请求失败 (${resp.status})`)) as APIError;
    err.status = resp.status;
    err.code = typeof data.code === 'string' ? data.code : undefined;
    throw err;
  }
  return data as T;
}

export function fetchServerInfo(baseUrl: string, timeoutMs = 15000): Promise<ServerInfo> {
  return reqJSON<ServerInfo>(baseUrl, 'GET', '/api/server-info', undefined, undefined, timeoutMs);
}

export async function pingServer(baseUrl: string): Promise<{ info: ServerInfo; rttMs: number }> {
  const t0 = performance.now();
  const info = await fetchServerInfo(baseUrl, 6000);
  return { info, rttMs: Math.max(1, Math.round(performance.now() - t0)) };
}

export function login(
  baseUrl: string,
  payload: { password: string; totp?: string; recovery_code?: string },
): Promise<LoginResp> {
  return reqJSON<LoginResp>(baseUrl, 'POST', '/api/auth/login', undefined, payload);
}

export function logout(baseUrl: string, token: string, all = false): Promise<{ ok: boolean }> {
  return reqJSON<{ ok: boolean }>(baseUrl, 'POST', '/api/auth/logout', token, { all });
}

export function getProfile(baseUrl: string, token: string): Promise<ProfileResp> {
  return reqJSON<ProfileResp>(baseUrl, 'GET', '/api/account/profile', token);
}

export function changePassword(
  baseUrl: string,
  token: string,
  currentPassword: string,
  newPassword: string,
): Promise<LoginResp & { host_token?: string }> {
  return reqJSON(baseUrl, 'POST', '/api/account/change-password', token, {
    current_password: currentPassword,
    new_password: newPassword,
  });
}

export function prepareTOTP(baseUrl: string, token: string): Promise<TOTPPrepareResp> {
  return reqJSON<TOTPPrepareResp>(baseUrl, 'POST', '/api/account/totp/prepare', token);
}

export function confirmTOTP(baseUrl: string, token: string, code: string): Promise<TOTPConfirmResp> {
  return reqJSON<TOTPConfirmResp>(baseUrl, 'POST', '/api/account/totp/confirm', token, { code });
}

export function disableTOTP(
  baseUrl: string,
  token: string,
  payload: { password: string; code?: string; recovery_code?: string },
): Promise<{ ok: boolean; totp_enabled: boolean }> {
  return reqJSON(baseUrl, 'POST', '/api/account/totp/disable', token, payload);
}

export function rotateHostToken(baseUrl: string, token: string): Promise<{ ok: boolean; host_token: string }> {
  return reqJSON(baseUrl, 'POST', '/api/account/host-token/rotate', token);
}

export function updateServerSettings(
  baseUrl: string,
  token: string,
  payload: { server_name?: string; account_name?: string; turn_public_ip?: string },
): Promise<{ ok: boolean; server_name: string; account_name: string; turn_public_ip: string; turn_enabled: boolean }> {
  return reqJSON(baseUrl, 'PUT', '/api/server/settings', token, payload);
}

export function updateDeviceMeta(
  baseUrl: string,
  token: string,
  payload: { device_id?: string; mac_address?: string; device_name?: string; note: string; group: string },
): Promise<{ ok: boolean }> {
  return reqJSON(baseUrl, 'PUT', '/api/devices/meta', token, payload);
}

export function deleteOfflineDevice(
  baseUrl: string,
  token: string,
  payload: { device_id?: string; mac_address?: string; device_name?: string },
): Promise<{ ok: boolean }> {
  return reqJSON(baseUrl, 'DELETE', '/api/devices', token, payload);
}

export interface ServerUpdateStatus {
  state: 'idle' | 'running' | 'restarting' | 'done' | 'error';
  percent: number;
  current_version: string;
  latest_version?: string;
  channel?: string;
  used_mirror?: string;
  has_update: boolean;
  notes?: string;
  message?: string;
  logs?: string[];
  in_docker: boolean;
  can_auto_restart: boolean;
  goos: string;
  goarch: string;
  updated_at: number;
}

export function getServerUpdateStatus(baseUrl: string, token: string): Promise<ServerUpdateStatus> {
  return reqJSON<ServerUpdateStatus>(baseUrl, 'GET', '/api/server/update/status', token);
}

export function checkServerUpdate(
  baseUrl: string,
  token: string,
  payload: { repo?: string; channel?: 'stable' | 'main'; cn_accel?: boolean; custom_mirror?: string },
): Promise<ServerUpdateStatus> {
  return reqJSON<ServerUpdateStatus>(baseUrl, 'POST', '/api/server/update/check', token, payload);
}

export function applyServerUpdate(
  baseUrl: string,
  token: string,
  payload: { repo?: string; channel?: 'stable' | 'main'; cn_accel?: boolean; custom_mirror?: string; force?: boolean },
): Promise<ServerUpdateStatus> {
  return reqJSON<ServerUpdateStatus>(baseUrl, 'POST', '/api/server/update/apply', token, payload);
}
