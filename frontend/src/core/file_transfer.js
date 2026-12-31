// Bidirectional chunked file transfer over WebRTC "file" DataChannel.

const CHUNK_SIZE = 16000;
const HIGH_WATER_MARK = 1024 * 1024; // 1 MB backpressure limit
const MAX_BROWSER_DOWNLOAD_BYTES = 1024 * 1024 * 1024; // 1 GiB memory cap
const MAX_HASH_BYTES = 256 * 1024 * 1024; // 256 MiB SHA-256 verification cap

const encoder = new TextEncoder();
const decoder = new TextDecoder();

async function computeSHA256Hex(source) {
  if (!globalThis.crypto?.subtle) return '';
  let buf;
  if (source instanceof Blob) {
    if (source.size > MAX_HASH_BYTES) return '';
    buf = await source.arrayBuffer();
  } else if (Array.isArray(source)) {
    const blob = new Blob(source);
    if (blob.size > MAX_HASH_BYTES) return '';
    buf = await blob.arrayBuffer();
  } else {
    return '';
  }
  const digest = await globalThis.crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}

function encodeChunk(id, payloadBytes) {
  const idBytes = encoder.encode(id);
  const out = new Uint8Array(1 + idBytes.length + payloadBytes.length);
  out[0] = idBytes.length;
  out.set(idBytes, 1);
  out.set(payloadBytes, 1 + idBytes.length);
  return out.buffer;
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
      this.h.onReady?.(false);
      this._flushLowResolvers();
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

  detachChannel() {
    this._flushLowResolvers();
    for (const up of this.uploads.values()) {
      up.cancelled = true;
      up.ackResolve?.(false);
    }
    for (const dl of this.downloads.values()) {
      if (dl.nativeSave) {
        try { globalThis.window?.PlumeAndroid?.cancelFileSave?.(dl.id); } catch {}
      }
    }
    this.uploads.clear();
    this.downloads.clear();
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
        if (android?.startFileSave && android?.writeFileChunk && android?.finishFileSave) {
          try {
            nativeSave = Boolean(android.startFileSave(msg.id, name));
          } catch {
            nativeSave = false;
          }
        }
        const dl = {
          id: msg.id,
          name,
          size,
          received: 0,
          nativeSave,
          chunks: [],
          startTs: performance.now(),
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

  async _finalizeDownload(dl, msg) {
    const expectedSize = typeof msg.size === 'number' ? msg.size : dl.size;
    if (dl.nativeSave) {
      let res = { ok: false, error: '原生保存失败', path: '' };
      try {
        const raw = globalThis.window?.PlumeAndroid?.finishFileSave?.(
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

    const blob = new Blob(dl.chunks);
    dl.chunks = [];

    if (msg.sha256 && globalThis.crypto?.subtle && dl.received <= MAX_HASH_BYTES) {
      try {
        const actual = await computeSHA256Hex(blob);
        if (actual && actual !== String(msg.sha256).toLowerCase()) {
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
      } catch {
        this._upsertTask({
          id: dl.id,
          dir: 'down',
          name: dl.name,
          done: dl.received,
          total: expectedSize || dl.received,
          speedMBs: 0,
          status: 'error',
          error: 'SHA-256 校验异常',
        });
        this.h.onToast?.(`下载文件校验异常：${dl.name}`);
        return;
      }
    }

    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = dl.name;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 5000);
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
      const ok = Boolean(
        globalThis.window?.PlumeAndroid?.writeFileChunk?.(decoded.id, uint8ToBase64(decoded.payload)),
      );
      if (!ok) {
        this.cancel(decoded.id);
        this.h.onToast?.(`写入手机存储失败：${dl.name}`);
        return;
      }
    } else {
      if (nextBytes > MAX_BROWSER_DOWNLOAD_BYTES || (dl.size > 0 && nextBytes > dl.size)) {
        this.cancel(decoded.id);
        this.h.onToast?.(`下载已中止：文件超出安全大小限制 (${dl.name})`);
        return;
      }
      dl.chunks.push(decoded.payload.slice());
    }
    dl.received = nextBytes;
    const dt = Math.max(0.05, (performance.now() - dl.startTs) / 1000);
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

    const ackPromise = new Promise((resolve) => {
      up.ackResolve = resolve;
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
      this.uploads.delete(id);
      return;
    }

    const startTs = performance.now();
    let offset = 0;
    let lastUiTs = 0;

    while (offset < file.size) {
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
      const end = Math.min(offset + CHUNK_SIZE, file.size);
      const slice = await file.slice(offset, end).arrayBuffer();
      if (up.cancelled || !this.isOpen()) {
        this.uploads.delete(id);
        return;
      }
      const frame = encodeChunk(id, new Uint8Array(slice));
      try {
        this.dc.send(frame);
      } catch (e) {
        this._upsertTask({
          id,
          dir: 'up',
          name: file.name,
          done: offset,
          total: file.size,
          speedMBs: 0,
          status: 'error',
          error: e instanceof Error ? e.message : '发送中断',
        });
        this.uploads.delete(id);
        return;
      }
      offset = end;

      const now = performance.now();
      if (now - lastUiTs > 80 || offset === file.size) {
        lastUiTs = now;
        const dt = Math.max(0.05, (now - startTs) / 1000);
        this._upsertTask({
          id,
          dir: 'up',
          name: file.name,
          done: offset,
          total: file.size,
          speedMBs: (offset / 1048576) / dt,
          status: 'active',
        });
      }
    }

    let sha256 = '';
    if (globalThis.crypto?.subtle && file.size <= MAX_HASH_BYTES) {
      try {
        sha256 = await computeSHA256Hex(file);
      } catch {}
    }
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
    }
    const dl = this.downloads.get(id);
    if (dl?.nativeSave) {
      try { globalThis.window?.PlumeAndroid?.cancelFileSave?.(id); } catch {}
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
