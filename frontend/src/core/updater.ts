import { fetchNativeUpdateManifest } from '@/bridge/native';

export interface UpdateAsset {
  url: string;
  sha256: string;
  size: number;
  filename: string;
}

export interface UpdateManifest {
  version: string;
  channel: 'stable' | 'main';
  published_at: string;
  notes: string;
  assets: {
    windows_pc?: UpdateAsset;
    windows_server?: UpdateAsset;
    android_apk?: UpdateAsset;
    linux_amd64?: UpdateAsset;
    linux_arm64?: UpdateAsset;
  };
}

export interface UpdateCheckResult {
  hasUpdate: boolean;
  currentVersion: string;
  latestVersion: string;
  channel: 'stable' | 'main';
  manifest: UpdateManifest;
  usedMirror: string;
  resolvedUrl: string;
  candidateUrls: string[];
  asset: UpdateAsset | null;
}

export const DEFAULT_GITHUB_REPO = 'plumebot/plumeDesk';

export const DEFAULT_CN_MIRRORS = [
  'https://gh-proxy.com/',
  'https://ghfast.top/',
  'https://mirror.ghproxy.com/',
];

export function buildCandidateUrls(
  rawUrl: string,
  cnAccel: boolean,
  customMirror = '',
): Array<{ mirror: string; url: string }> {
  const out: Array<{ mirror: string; url: string }> = [];
  if (cnAccel) {
    const trimmed = customMirror.trim();
    if (trimmed && /^https:\/\//i.test(trimmed)) {
      const prefix = trimmed.endsWith('/') ? trimmed : `${trimmed}/`;
      out.push({ mirror: prefix, url: `${prefix}${rawUrl}` });
    }
    for (const m of DEFAULT_CN_MIRRORS) {
      out.push({ mirror: m, url: `${m}${rawUrl}` });
    }
  }
  out.push({ mirror: 'direct', url: rawUrl });
  return out;
}

export function compareVersions(a: string, b: string): number {
  const parse = (v: string) => {
    const cleaned = v.replace(/^v/i, '');
    const dash = cleaned.indexOf('-');
    const core = (dash >= 0 ? cleaned.slice(0, dash) : cleaned).split('.').map((n) => parseInt(n, 10) || 0);
    const pre = dash >= 0 ? cleaned.slice(dash + 1) : '';
    return { core, pre };
  };
  const pa = parse(a);
  const pb = parse(b);
  const len = Math.max(pa.core.length, pb.core.length);
  for (let i = 0; i < len; i++) {
    const da = pa.core[i] || 0;
    const db = pb.core[i] || 0;
    if (da !== db) return da < db ? -1 : 1;
  }
  // SemVer: release without prerelease > prerelease with same core version.
  if (pa.pre && !pb.pre) return -1;
  if (!pa.pre && pb.pre) return 1;
  if (pa.pre && pb.pre && pa.pre !== pb.pre) {
    return pa.pre < pb.pre ? -1 : 1;
  }
  return 0;
}

function buildUpdateCheckResult(
  manifest: UpdateManifest,
  usedMirror: string,
  opts: {
    repo: string;
    channel: 'stable' | 'main';
    cnAccel: boolean;
    customMirror?: string;
    currentVersion: string;
    platform: 'pc' | 'android' | 'web';
  },
): UpdateCheckResult {
  const asset =
    opts.platform === 'android'
      ? manifest.assets?.android_apk || null
      : opts.platform === 'pc'
        ? manifest.assets?.windows_pc || null
        : null;

  let resolvedUrl = '';
  let candidateUrls: string[] = [];
  if (asset?.url) {
    if (!/^[a-fA-F0-9]{64}$/.test((asset.sha256 || '').trim())) {
      throw new Error('更新清单缺少合法的 SHA-256 校验值');
    }
    const fullAssetUrl = asset.url.startsWith('http')
      ? asset.url
      : `https://github.com/${opts.repo}/releases/download/${opts.channel === 'main' ? 'main-latest' : `v${manifest.version.replace(/^v/i, '')}`}/${asset.url}`;
    if (!/^https:\/\//i.test(fullAssetUrl)) {
      throw new Error('更新包下载地址必须使用 HTTPS 协议');
    }
    const assetCandidates = buildCandidateUrls(fullAssetUrl, opts.cnAccel, opts.customMirror);
    const ordered = [
      ...assetCandidates.filter((c) => c.mirror === usedMirror),
      ...assetCandidates.filter((c) => c.mirror !== usedMirror),
    ];
    candidateUrls = ordered.map((c) => c.url);
    resolvedUrl = candidateUrls[0] || fullAssetUrl;
  }

  const cur = opts.currentVersion || '0.0.0';
  const hasUpdate =
    opts.channel === 'main'
      ? cur !== manifest.version
      : compareVersions(cur, manifest.version) < 0;

  return {
    hasUpdate,
    currentVersion: cur,
    latestVersion: manifest.version,
    channel: opts.channel,
    manifest,
    usedMirror,
    resolvedUrl,
    candidateUrls,
    asset,
  };
}

export async function checkForUpdates(opts: {
  repo?: string;
  channel: 'stable' | 'main';
  cnAccel: boolean;
  customMirror?: string;
  currentVersion: string;
  platform: 'pc' | 'android' | 'web';
}): Promise<UpdateCheckResult> {
  const repo = (opts.repo || DEFAULT_GITHUB_REPO).trim();
  const baseRaw =
    opts.channel === 'main'
      ? `https://github.com/${repo}/releases/download/main-latest/update-manifest.json`
      : `https://github.com/${repo}/releases/latest/download/update-manifest.json`;

  const candidates = buildCandidateUrls(baseRaw, opts.cnAccel, opts.customMirror);

  // Use native HTTP client on PC/Android to honor VPN/system proxies and bypass WebView CORS.
  if (opts.platform === 'pc' || opts.platform === 'android') {
    const nativeRes = await fetchNativeUpdateManifest(candidates.map((c) => c.url));
    if (nativeRes) {
      const manifest = JSON.parse(nativeRes.body) as UpdateManifest;
      const matched = candidates.find((c) => c.url === nativeRes.usedUrl);
      const usedMirror = matched ? matched.mirror : nativeRes.usedUrl.startsWith('https://github.com/') ? 'direct' : nativeRes.usedUrl;
      return buildUpdateCheckResult(manifest, usedMirror, { ...opts, repo });
    }
  }

  let lastErr: unknown = null;
  for (const cand of candidates) {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 8000);
    try {
      const resp = await fetch(`${cand.url}?t=${Date.now()}`, { signal: ctrl.signal });
      clearTimeout(timer);
      if (!resp.ok) {
        lastErr = new Error(`HTTP ${resp.status}`);
        continue;
      }
      const manifest = (await resp.json()) as UpdateManifest;
      return buildUpdateCheckResult(manifest, cand.mirror, { ...opts, repo });
    } catch (e) {
      clearTimeout(timer);
      lastErr = e;
    }
  }
  throw lastErr instanceof Error ? lastErr : new Error('无法拉取更新清单');
}
