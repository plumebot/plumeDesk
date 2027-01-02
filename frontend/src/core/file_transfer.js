// Bidirectional chunked file transfer over WebRTC "file" DataChannel.

const CHUNK_SIZE = 16000;
const UPLOAD_READ_BLOCK_SIZE = 1024 * 1024; // 1 MiB read block per disk slice
const ANDROID_NATIVE_BATCH_SIZE = 256 * 1024; // 256 KiB batched JNI write buffer
const HIGH_WATER_MARK = 1024 * 1024; // 1 MB backpressure limit
const MAX_BROWSER_DOWNLOAD_BYTES = 1024 * 1024 * 1024; // 1 GiB memory cap
const MAX_HASH_BYTES = 256 * 1024 * 1024; // 256 MiB SHA-256 verification cap

const encoder = new TextEncoder();
const decoder = new TextDecoder();

const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

// Lightweight streaming FIPS 180-4 SHA-256 with O(1) memory overhead.
class Sha256 {
  constructor() {
    this.h = new Uint32Array([
      0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
      0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
    ]);
    this.w = new Uint32Array(64);
    this.block = new Uint8Array(64);
    this.blockLen = 0;
    this.bytesLo = 0;
    this.bytesHi = 0;
    this.finished = false;
    this.cachedHex = '';
  }

  _compress(data, offset) {
    const w = this.w;
    for (let i = 0; i < 16; i++) {
      const p = offset + (i << 2);
      w[i] = ((data[p] << 24) | (data[p + 1] << 16) | (data[p + 2] << 8) | data[p + 3]) >>> 0;
    }
    for (let i = 16; i < 64; i++) {
      const v15 = w[i - 15];
      const v2 = w[i - 2];
      const s0 = (((v15 >>> 7) | (v15 << 25)) ^ ((v15 >>> 18) | (v15 << 14)) ^ (v15 >>> 3)) >>> 0;
      const s1 = (((v2 >>> 17) | (v2 << 15)) ^ ((v2 >>> 19) | (v2 << 13)) ^ (v2 >>> 10)) >>> 0;
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }

    let a = this.h[0];
    let b = this.h[1];
    let c = this.h[2];
    let d = this.h[3];
    let e = this.h[4];
    let f = this.h[5];
    let g = this.h[6];
    let h = this.h[7];

    for (let i = 0; i < 64; i++) {
      const S1 = (((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7))) >>> 0;
      const ch = ((e & f) ^ ((~e) & g)) >>> 0;
      const temp1 = (h + S1 + ch + SHA256_K[i] + w[i]) >>> 0;
      const S0 = (((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10))) >>> 0;
      const maj = ((a & b) ^ (a & c) ^ (b & c)) >>> 0;
      const temp2 = (S0 + maj) >>> 0;

      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }

    this.h[0] = (this.h[0] + a) >>> 0;
    this.h[1] = (this.h[1] + b) >>> 0;
    this.h[2] = (this.h[2] + c) >>> 0;
    this.h[3] = (this.h[3] + d) >>> 0;
    this.h[4] = (this.h[4] + e) >>> 0;
    this.h[5] = (this.h[5] + f) >>> 0;
    this.h[6] = (this.h[6] + g) >>> 0;
    this.h[7] = (this.h[7] + h) >>> 0;
  }

  update(u8) {
    if (this.finished || !u8 || u8.length === 0) return;
    const len = u8.length;
    const newLo = (this.bytesLo + len) >>> 0;
    if (newLo < this.bytesLo) {
      this.bytesHi = (this.bytesHi + 1) >>> 0;
    }
    this.bytesLo = newLo;

    let offset = 0;
    if (this.blockLen > 0) {
      const need = 64 - this.blockLen;
      if (len < need) {
        this.block.set(u8, this.blockLen);
        this.blockLen += len;
        return;
      }
      this.block.set(u8.subarray(0, need), this.blockLen);
      this._compress(this.block, 0);
      this.blockLen = 0;
      offset = need;
    }

    while (offset + 64 <= len) {
      this._compress(u8, offset);
      offset += 64;
    }

    if (offset < len) {
      this.block.set(u8.subarray(offset), 0);
      this.blockLen = len - offset;
    }
  }

  hex() {
    if (this.finished) return this.cachedHex;
    this.finished = true;

    const bitHi = ((this.bytesHi << 3) | (this.bytesLo >>> 29)) >>> 0;
    const bitLo = (this.bytesLo << 3) >>> 0;

    this.block[this.blockLen++] = 0x80;
    if (this.blockLen > 56) {
      this.block.fill(0, this.blockLen, 64);
      this._compress(this.block, 0);
      this.blockLen = 0;
    }
    this.block.fill(0, this.blockLen, 56);
    this.block[56] = (bitHi >>> 24) & 0xff;
    this.block[57] = (bitHi >>> 16) & 0xff;
    this.block[58] = (bitHi >>> 8) & 0xff;
    this.block[59] = bitHi & 0xff;
    this.block[60] = (bitLo >>> 24) & 0xff;
    this.block[61] = (bitLo >>> 16) & 0xff;
    this.block[62] = (bitLo >>> 8) & 0xff;
    this.block[63] = bitLo & 0xff;
    this._compress(this.block, 0);

    let out = '';
    for (let i = 0; i < 8; i++) {
      out += this.h[i].toString(16).padStart(8, '0');
    }
    this.cachedHex = out;
    return out;
  }
}

function decodeChunk(arrayBuf) {
  const u8 = new Uint8Array(arrayBuf);
  if (u8.length < 2) return null;
  const idLen = u8[0];
  if (idLen === 0 || 1 + idLen > u8.length) return null;
  const id = decoder.decode(u8.subarray(1, 1 + idLen));
  const payload = u8.subarray(1 + idLen);
  return { id, payload };
}

function genID(prefix) {
  return `${prefix}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`;
}

function uint8ToBase64(u8) {
  let binary = '';
  const step = 0x8000;
  for (let i = 0; i < u8.length; i += step) {
    binary += String.fromCharCode.apply(null, u8.subarray(i, i + step));
  }
  return btoa(binary);
}

const pendingFileSaveCallbacks = new Map();

function dispatchFileSaveResult(reqId, resultJson) {
  const cb = pendingFileSaveCallbacks.get(reqId);
  if (!cb) return;
  pendingFileSaveCallbacks.delete(reqId);
  cb(resultJson);
}

function finishFileSaveNative(id, expectedSize, expectedSha256) {
  const android = globalThis.window?.PlumeAndroid;
  if (android?.finishFileSaveAsync) {
    if (globalThis.window.__plumeOnFileSaveResult !== dispatchFileSaveResult) {
      globalThis.window.__plumeOnFileSaveResult = dispatchFileSaveResult;
    }
    const reqId = genID('fs');
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        if (pendingFileSaveCallbacks.delete(reqId)) {
          resolve(JSON.stringify({ ok: false, error: '保存文件超时' }));
        }
      }, 60000);
      pendingFileSaveCallbacks.set(reqId, (rawJson) => {
        clearTimeout(timer);
        resolve(rawJson);
      });
      try {
        android.finishFileSaveAsync(reqId, id, expectedSize, expectedSha256);
      } catch (e) {
        clearTimeout(timer);
        pendingFileSaveCallbacks.delete(reqId);
        resolve(JSON.stringify({ ok: false, error: e instanceof Error ? e.message : '原生保存异常' }));
      }
    });
  }
  return Promise.resolve(android?.finishFileSave?.(id, expectedSize, expectedSha256) || '');
}

export class FileTransferClient {
  constructor(handlers = {}) {
    this.h = handlers;
    this.dc = null;
    this.currentDir = '';
    this.uploads = new Map();
    this.downloads = new Map();
    this.tasks = new Map(); // id -> task UI model
    this.lowResolvers = [];
  }

  attachChannel(dc) {
    this.detachChannel();
    this.dc = dc;
    dc.binaryType = 'arraybuffer';
    try {
      dc.bufferedAmountLowThreshold = 256 * 1024;
    } catch {}

    dc.onopen = () => {
      this.h.onReady?.(true);
      this.listDir('');
    };
    dc.onclose = () => {
      this._cleanupActiveTransfers('连接已断开');
      this.h.onReady?.(false);
    };
    dc.onbufferedamountlow = () => {
      this._flushLowResolvers();
    };
    dc.onmessage = (ev) => {
      if (typeof ev.data === 'string') {
        try {
          this._handleText(JSON.parse(ev.data));
        } catch {}
      } else if (ev.data instanceof ArrayBuffer) {
        this._handleBinary(ev.data);
      }
    };

    if (dc.readyState === 'open') {
      this.h.onReady?.(true);
      this.listDir('');
    }
  }

  _cleanupActiveTransfers(errMsg = '连接已断开') {
    this._flushLowResolvers();
    for (const up of this.uploads.values()) {
      up.cancelled = true;
      up.ackResolve?.(false);
    }
    for (const dl of this.downloads.values()) {
      dl.nativeBuf = null;
      dl.nativeBufLen = 0;
      if (dl.nativeSave) {
        try { globalThis.window?.PlumeAndroid?.cancelFileSave?.(dl.id); } catch {}
      }
    }
    this.uploads.clear();
    this.downloads.clear();
    let changed = false;
    for (const [id, task] of this.tasks.entries()) {
      if (task.status === 'active') {
        this.tasks.set(id, { ...task, status: 'error', error: errMsg });
        changed = true;
      }
    }
    if (changed) {
      this.h.onTasks?.([...this.tasks.values()]);
    }
  }

  detachChannel() {
    this._cleanupActiveTransfers('连接已断开');
    if (this.dc) {
      this.dc.onopen = null;
      this.dc.onclose = null;
      this.dc.onmessage = null;
      this.dc.onbufferedamountlow = null;
      this.dc = null;
    }
    this.h.onReady?.(false);
  }

  isOpen() {
    return Boolean(this.dc && this.dc.readyState === 'open');
  }

  _flushLowResolvers() {
    const list = this.lowResolvers.splice(0);
    for (const r of list) r();
  }

  _waitLowBuffer() {
    if (!this.dc || this.dc.readyState !== 'open') return Promise.resolve();
    if (this.dc.bufferedAmount <= 256 * 1024) return Promise.resolve();
    return new Promise((resolve) => {
      const done = () => {
        clearTimeout(timer);
        const idx = this.lowResolvers.indexOf(done);
        if (idx >= 0) this.lowResolvers.splice(idx, 1);
        resolve();
      };
      const timer = setTimeout(done, 2000);
      this.lowResolvers.push(done);
    });
  }

  _sendJSON(obj) {
    if (this.isOpen()) {
      this.dc.send(JSON.stringify(obj));
    }
  }

  listDir(path = '') {
    if (!this.isOpen()) return;
    this._sendJSON({ type: 'list_req', id: genID('ls'), path });
  }

  _upsertTask(task) {
    this.tasks.set(task.id, task);
    this.h.onTasks?.([...this.tasks.values()]);
  }

  _handleText(msg) {
    switch (msg.type) {
      case 'list_resp':
        if (msg.ok) {
          this.currentDir = msg.path || '';
        }
        this.h.onList?.(msg);
        break;

      case 'upload_ack': {
        const up = this.uploads.get(msg.id);
        if (up) {
          up.ackResolve?.(Boolean(msg.ok));
        }
        break;
      }

      case 'download_meta': {
        const name = msg.name || 'download.bin';
        const size = msg.size || 0;
        let nativeSave = false;
        const android = globalThis.window?.PlumeAndroid;
        const hasNativeSave = Boolean(
          android?.startFileSave && android?.writeFileChunk && (android?.finishFileSaveAsync || android?.finishFileSave),
        );
        if (!hasNativeSave && size > MAX_BROWSER_DOWNLOAD_BYTES) {
          this._sendJSON({ type: 'cancel', id: msg.id });
          this._upsertTask({
            id: msg.id,
            dir: 'down',
            name,
            done: 0,
            total: size,
            speedMBs: 0,
            status: 'error',
            error: '文件超出浏览器下载大小限制 (1 GiB)',
          });
          this.h.onToast?.(`无法下载：文件超出浏览器安全大小限制 (${name})`);
          break;
        }
        if (hasNativeSave) {
          try {
            nativeSave = Boolean(android.startFileSave(msg.id, name));
          } catch {
            nativeSave = false;
          }
        }
        if (!nativeSave && size > MAX_BROWSER_DOWNLOAD_BYTES) {
          this._sendJSON({ type: 'cancel', id: msg.id });
          this._upsertTask({
            id: msg.id,
            dir: 'down',
            name,
            done: 0,
            total: size,
            speedMBs: 0,
            status: 'error',
            error: '文件超出浏览器下载大小限制 (1 GiB)',
          });
          this.h.onToast?.(`无法下载：文件超出浏览器安全大小限制 (${name})`);
          break;
        }
        const dl = {
          id: msg.id,
          name,
          size,
          received: 0,
          nativeSave,
          nativeBuf: nativeSave ? new Uint8Array(ANDROID_NATIVE_BATCH_SIZE) : null,
          nativeBufLen: 0,
          chunks: [],
          hasher: nativeSave || size > MAX_HASH_BYTES ? null : new Sha256(),
          startTs: performance.now(),
          lastUiTs: 0,
        };
        this.downloads.set(msg.id, dl);
        this._upsertTask({
          id: dl.id,
          dir: 'down',
          name: dl.name,
          done: 0,
          total: dl.size,
          speedMBs: 0,
          status: 'active',
        });
        break;
      }

      case 'download_done': {
        const dl = this.downloads.get(msg.id);
        if (!dl) break;
        this.downloads.delete(msg.id);
        this._finalizeDownload(dl, msg);
        break;
      }

      case 'result': {
        const task = this.tasks.get(msg.id);
        if (task) {
          this._upsertTask({
            ...task,
            done: msg.ok ? (msg.size || task.total) : task.done,
            status: msg.ok ? 'done' : 'error',
            error: msg.error || '',
          });
        }
        const up = this.uploads.get(msg.id);
        if (up) {
          up.cancelled = true;
          up.ackResolve?.(false);
          this.uploads.delete(msg.id);
        }
        const dl = this.downloads.get(msg.id);
        if (dl) {
          dl.nativeBuf = null;
          dl.nativeBufLen = 0;
          if (dl.nativeSave) {
            try { globalThis.window?.PlumeAndroid?.cancelFileSave?.(dl.id); } catch {}
          }
          this.downloads.delete(msg.id);
        }
        if (msg.ok && msg.saved_path) {
          this.h.onToast?.(`上传完成：${msg.saved_path}`);
          this.listDir(this.currentDir);
        } else if (!msg.ok && msg.error && msg.error !== '已取消') {
          this.h.onToast?.(`传输失败：${msg.error}`);
        }
        break;
      }
    }
  }

  _flushNativeDownloadBuf(dl) {
    if (!dl?.nativeSave || !dl.nativeBuf || dl.nativeBufLen <= 0) return true;
    const chunk = dl.nativeBuf.subarray(0, dl.nativeBufLen);
    dl.nativeBufLen = 0;
    return Boolean(globalThis.window?.PlumeAndroid?.writeFileChunk?.(dl.id, uint8ToBase64(chunk)));
  }

  async _finalizeDownload(dl, msg) {
    const expectedSize = typeof msg.size === 'number' ? msg.size : dl.size;
    if (dl.nativeSave) {
      if (!this._flushNativeDownloadBuf(dl)) {
        dl.nativeBuf = null;
        try { globalThis.window?.PlumeAndroid?.cancelFileSave?.(dl.id); } catch {}
        this._upsertTask({
          id: dl.id,
          dir: 'down',
          name: dl.name,
          done: dl.received,
          total: expectedSize || dl.received,
          speedMBs: 0,
          status: 'error',
          error: '写入手机存储失败',
        });
        this.h.onToast?.(`写入手机存储失败：${dl.name}`);
        return;
      }
      dl.nativeBuf = null;
      let res = { ok: false, error: '原生保存失败', path: '' };
      try {
        const raw = await finishFileSaveNative(
          dl.id,
          expectedSize > 0 ? expectedSize : -1,
          msg.sha256 || '',
        );
        if (raw) res = JSON.parse(raw);
      } catch (e) {
        res = { ok: false, error: e instanceof Error ? e.message : '原生保存异常', path: '' };
      }
      if (!res.ok) {
        this._upsertTask({
          id: dl.id,
          dir: 'down',
          name: dl.name,
          done: dl.received,
          total: expectedSize || dl.received,
          speedMBs: 0,
          status: 'error',
          error: res.error || '保存失败',
        });
        this.h.onToast?.(`下载失败：${res.error || dl.name}`);
        return;
      }
      this._upsertTask({
        id: dl.id,
        dir: 'down',
        name: dl.name,
        done: dl.received,
        total: expectedSize || dl.received,
        speedMBs: 0,
        status: 'done',
      });
      this.h.onToast?.(`已保存至 ${res.path || dl.name}`);
      return;
    }

    if (expectedSize > 0 && dl.received !== expectedSize) {
      this._upsertTask({
        id: dl.id,
        dir: 'down',
        name: dl.name,
        done: dl.received,
        total: expectedSize,
        speedMBs: 0,
        status: 'error',
        error: '下载文件大小校验失败',
      });
      this.h.onToast?.(`下载文件大小校验失败：${dl.name}`);
      return;
    }

    if (msg.sha256 && dl.hasher && dl.received <= MAX_HASH_BYTES) {
      const actual = dl.hasher.hex();
      if (actual !== String(msg.sha256).toLowerCase()) {
        dl.chunks = [];
        this._upsertTask({
          id: dl.id,
          dir: 'down',
          name: dl.name,
          done: dl.received,
          total: expectedSize || dl.received,
          speedMBs: 0,
          status: 'error',
          error: '下载文件 SHA-256 校验失败',
        });
        this.h.onToast?.(`下载文件 SHA-256 校验失败：${dl.name}`);
        return;
      }
    }

    const blob = new Blob(dl.chunks);
    dl.chunks = [];

    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = dl.name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
    this._upsertTask({
      id: dl.id,
      dir: 'down',
      name: dl.name,
      done: dl.received,
      total: expectedSize || dl.received,
      speedMBs: 0,
      status: 'done',
    });
    this.h.onToast?.(`下载完成：${dl.name}`);
  }

  _handleBinary(arrayBuf) {
    const decoded = decodeChunk(arrayBuf);
    if (!decoded) return;
    const dl = this.downloads.get(decoded.id);
    if (!dl) return;
    const nextBytes = dl.received + decoded.payload.byteLength;
    if (dl.nativeSave) {
      if (dl.size > 0 && nextBytes > dl.size) {
        this.cancel(decoded.id);
        this.h.onToast?.(`下载已中止：文件超出声明大小 (${dl.name})`);
        return;
      }
      const payload = decoded.payload;
      if (dl.nativeBuf) {
        if (payload.byteLength >= dl.nativeBuf.byteLength) {
          if (!this._flushNativeDownloadBuf(dl)) {
            this.cancel(decoded.id);
            this.h.onToast?.(`写入手机存储失败：${dl.name}`);
            return;
          }
          const ok = Boolean(
            globalThis.window?.PlumeAndroid?.writeFileChunk?.(decoded.id, uint8ToBase64(payload)),
          );
          if (!ok) {
            this.cancel(decoded.id);
            this.h.onToast?.(`写入手机存储失败：${dl.name}`);
            return;
          }
        } else {
          if (dl.nativeBufLen + payload.byteLength > dl.nativeBuf.byteLength) {
            if (!this._flushNativeDownloadBuf(dl)) {
              this.cancel(decoded.id);
              this.h.onToast?.(`写入手机存储失败：${dl.name}`);
              return;
            }
          }
          dl.nativeBuf.set(payload, dl.nativeBufLen);
          dl.nativeBufLen += payload.byteLength;
          if (dl.nativeBufLen >= dl.nativeBuf.byteLength) {
            if (!this._flushNativeDownloadBuf(dl)) {
              this.cancel(decoded.id);
              this.h.onToast?.(`写入手机存储失败：${dl.name}`);
              return;
            }
          }
        }
      } else {
        const ok = Boolean(
          globalThis.window?.PlumeAndroid?.writeFileChunk?.(decoded.id, uint8ToBase64(payload)),
        );
        if (!ok) {
          this.cancel(decoded.id);
          this.h.onToast?.(`写入手机存储失败：${dl.name}`);
          return;
        }
      }
    } else {
      if (nextBytes > MAX_BROWSER_DOWNLOAD_BYTES || (dl.size > 0 && nextBytes > dl.size)) {
        this.cancel(decoded.id);
        this.h.onToast?.(`下载已中止：文件超出安全大小限制 (${dl.name})`);
        return;
      }
      if (dl.hasher) {
        if (nextBytes <= MAX_HASH_BYTES) {
          dl.hasher.update(decoded.payload);
        } else {
          dl.hasher = null;
        }
      }
      dl.chunks.push(decoded.payload.slice());
    }
    dl.received = nextBytes;
    const now = performance.now();
    if (now - dl.lastUiTs >= 80 || (dl.size > 0 && dl.received >= dl.size)) {
      dl.lastUiTs = now;
      const dt = Math.max(0.05, (now - dl.startTs) / 1000);
      this._upsertTask({
        id: dl.id,
        dir: 'down',
        name: dl.name,
        done: dl.received,
        total: dl.size,
        speedMBs: (dl.received / 1048576) / dt,
        status: 'active',
      });
    }
  }

  async uploadFiles(fileList, targetDir = '') {
    if (!this.isOpen()) {
      this.h.onToast?.('文件通道尚未就绪');
      return;
    }
    const dir = targetDir || this.currentDir;
    for (const file of Array.from(fileList)) {
      await this._uploadOne(file, dir);
    }
  }

  async _uploadOne(file, dir) {
    const id = genID('up');
    const up = { id, cancelled: false, ackResolve: null };
    this.uploads.set(id, up);

    this._upsertTask({
      id,
      dir: 'up',
      name: file.name,
      done: 0,
      total: file.size,
      speedMBs: 0,
      status: 'active',
    });

    let ackTimer = null;
    let ackTimedOut = false;
    const ackPromise = new Promise((resolve) => {
      let settled = false;
      const done = (val) => {
        if (settled) return;
        settled = true;
        if (ackTimer) {
          clearTimeout(ackTimer);
          ackTimer = null;
        }
        resolve(val);
      };
      up.ackResolve = done;
      ackTimer = setTimeout(() => {
        ackTimedOut = true;
        done(false);
      }, 15000);
    });
    this._sendJSON({
      type: 'upload_meta',
      id,
      dir,
      name: file.name,
      size: file.size,
    });

    const ok = await ackPromise;
    if (!ok || up.cancelled || !this.isOpen()) {
      if (ackTimedOut && !up.cancelled) {
        this._sendJSON({ type: 'cancel', id });
        this._upsertTask({
          id,
          dir: 'up',
          name: file.name,
          done: 0,
          total: file.size,
          speedMBs: 0,
          status: 'error',
          error: '等待主机响应超时',
        });
        this.h.onToast?.(`上传超时：${file.name}`);
      }
      this.uploads.delete(id);
      return;
    }

    const startTs = performance.now();
    const idBytes = encoder.encode(id);
    const headerLen = 1 + idBytes.length;
    const frameBuf = new Uint8Array(headerLen + CHUNK_SIZE);
    frameBuf[0] = idBytes.length;
    frameBuf.set(idBytes, 1);
    const hasher = file.size <= MAX_HASH_BYTES ? new Sha256() : null;
    let offset = 0;
    let lastUiTs = 0;

    while (offset < file.size) {
      if (up.cancelled || !this.isOpen()) {
        this._sendJSON({ type: 'cancel', id });
        this.uploads.delete(id);
        return;
      }
      const blockEnd = Math.min(offset + UPLOAD_READ_BLOCK_SIZE, file.size);
      const blockBuf = await file.slice(offset, blockEnd).arrayBuffer();
      if (up.cancelled || !this.isOpen()) {
        this._sendJSON({ type: 'cancel', id });
        this.uploads.delete(id);
        return;
      }
      const blockBytes = new Uint8Array(blockBuf);
      if (hasher) {
        hasher.update(blockBytes);
      }

      let blockPos = 0;
      while (blockPos < blockBytes.byteLength) {
        if (up.cancelled || !this.isOpen()) {
          this._sendJSON({ type: 'cancel', id });
          this.uploads.delete(id);
          return;
        }
        while (this.dc && this.dc.bufferedAmount > HIGH_WATER_MARK) {
          await this._waitLowBuffer();
          if (up.cancelled || !this.isOpen()) {
            this.uploads.delete(id);
            return;
          }
        }
        const chunkEnd = Math.min(blockPos + CHUNK_SIZE, blockBytes.byteLength);
        const chunk = blockBytes.subarray(blockPos, chunkEnd);
        frameBuf.set(chunk, headerLen);
        try {
          this.dc.send(frameBuf.subarray(0, headerLen + chunk.byteLength));
        } catch (e) {
          this._upsertTask({
            id,
            dir: 'up',
            name: file.name,
            done: offset + blockPos,
            total: file.size,
            speedMBs: 0,
            status: 'error',
            error: e instanceof Error ? e.message : '发送中断',
          });
          this.uploads.delete(id);
          return;
        }
        blockPos = chunkEnd;
        const sentBytes = offset + blockPos;

        const now = performance.now();
        if (now - lastUiTs > 80 || sentBytes === file.size) {
          lastUiTs = now;
          const dt = Math.max(0.05, (now - startTs) / 1000);
          this._upsertTask({
            id,
            dir: 'up',
            name: file.name,
            done: sentBytes,
            total: file.size,
            speedMBs: (sentBytes / 1048576) / dt,
            status: 'active',
          });
        }
      }
      offset = blockEnd;
    }

    const sha256 = hasher ? hasher.hex() : '';
    if (up.cancelled || !this.isOpen()) {
      this._sendJSON({ type: 'cancel', id });
      this.uploads.delete(id);
      return;
    }
    const doneMsg = { type: 'upload_done', id };
    if (sha256) doneMsg.sha256 = sha256;
    this._sendJSON(doneMsg);
    this.uploads.delete(id);
  }

  downloadFile(remotePath) {
    if (!this.isOpen()) {
      this.h.onToast?.('文件通道尚未就绪');
      return;
    }
    this._sendJSON({
      type: 'download_req',
      id: genID('dl'),
      path: remotePath,
    });
  }

  cancel(id) {
    const up = this.uploads.get(id);
    if (up) {
      up.cancelled = true;
      up.ackResolve?.(false);
      this.uploads.delete(id);
    }
    this._flushLowResolvers();
    const dl = this.downloads.get(id);
    if (dl) {
      dl.nativeBuf = null;
      dl.nativeBufLen = 0;
      if (dl.nativeSave) {
        try { globalThis.window?.PlumeAndroid?.cancelFileSave?.(id); } catch {}
      }
    }
    this.downloads.delete(id);
    this._sendJSON({ type: 'cancel', id });
    const task = this.tasks.get(id);
    if (task) {
      this._upsertTask({ ...task, status: 'error', error: '已取消' });
    }
  }
}

export function formatBytes(bytes) {
  if (!bytes || bytes <= 0) return '0 B';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1048576) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1073741824) return `${(bytes / 1048576).toFixed(1)} MB`;
  return `${(bytes / 1073741824).toFixed(2)} GB`;
}
