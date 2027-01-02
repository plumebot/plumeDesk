// PC keyboard, mouse (absolute & pointer-lock relative) input mapping and video coordinate helpers.

export function getVideoDrawBox(video, fallbackSize = null) {
  if (!video) return null;
  const rect = video.getBoundingClientRect();
  if (rect.width === 0 || rect.height === 0) return null;

  let vw = video.videoWidth;
  let vh = video.videoHeight;
  if (!(vw > 0 && vh > 0)) {
    if (fallbackSize && fallbackSize.width > 0 && fallbackSize.height > 0) {
      vw = fallbackSize.width;
      vh = fallbackSize.height;
    } else {
      vw = rect.width;
      vh = rect.height;
    }
  }
  const videoAspect = vw / vh;
  const elemAspect = rect.width / rect.height;

  let drawW = rect.width;
  let drawH = rect.height;
  let offX = 0;
  let offY = 0;

  if (videoAspect > elemAspect) {
    drawH = rect.width / videoAspect;
    offY = (rect.height - drawH) / 2;
  } else {
    drawW = rect.height * videoAspect;
    offX = (rect.width - drawW) / 2;
  }

  return {
    left: rect.left + offX,
    top: rect.top + offY,
    width: drawW,
    height: drawH,
  };
}

export function getVideoNormCoords(video, clientX, clientY, fallbackSize = null) {
  const box = getVideoDrawBox(video, fallbackSize);
  if (!box || box.width === 0 || box.height === 0) return null;

  const x = (clientX - box.left) / box.width;
  const y = (clientY - box.top) / box.height;
  return {
    x: Math.max(0, Math.min(1, x)),
    y: Math.max(0, Math.min(1, y)),
  };
}

export function videoNormToClient(video, normX, normY, fallbackSize = null) {
  const box = getVideoDrawBox(video, fallbackSize);
  if (!box) return null;
  const nx = Math.max(0, Math.min(1, normX));
  const ny = Math.max(0, Math.min(1, normY));
  return {
    x: box.left + nx * box.width,
    y: box.top + ny * box.height,
  };
}

export class PCInputController {
  constructor(video, client, isActiveFn, opts = {}) {
    this.video = video;
    this.client = client;
    this.isActive = isActiveFn;
    this.onBeforePaste = opts.onBeforePaste || null;
    this.getFallbackSize = opts.getFallbackSize || null;
    this.shouldIgnoreMetaKeys = opts.shouldIgnoreMetaKeys || null;
    this.disableMouse = Boolean(opts.disableMouse);
    this.pointerLocked = false;
    this.windowFocused = typeof document !== 'undefined' ? document.hasFocus() : true;
    this.nativeForeground = true;
    this.lastMoveTs = 0;
    this.lastTouchTs = 0;
    this._pendingMove = null;
    this._moveTimer = null;
    this._relDx = 0;
    this._relDy = 0;
    this._relTimer = null;
    this._relRafId = null;
    this._destroyed = false;
    this._cachedBox = null;
    this._cachedBoxVW = 0;
    this._cachedBoxVH = 0;
    this._resizeObserver = null;
    this.pressedKeys = new Set();
    this.pressedButtons = new Set();
    this._abort = new AbortController();
    this._bind();
  }

  _invalidateBoxCache() {
    this._cachedBox = null;
  }

  _getNormCoordsCached(clientX, clientY) {
    const v = this.video;
    if (!v) return null;
    const vw = v.videoWidth || 0;
    const vh = v.videoHeight || 0;
    let box;
    if (vw === 0 || vh === 0) {
      box = getVideoDrawBox(v, this._fallbackSize());
    } else {
      if (!this._cachedBox || this._cachedBoxVW !== vw || this._cachedBoxVH !== vh) {
        this._cachedBox = getVideoDrawBox(v, this._fallbackSize());
        this._cachedBoxVW = vw;
        this._cachedBoxVH = vh;
      }
      box = this._cachedBox;
    }
    if (!box || box.width === 0 || box.height === 0) return null;
    const x = (clientX - box.left) / box.width;
    const y = (clientY - box.top) / box.height;
    return {
      x: Math.max(0, Math.min(1, x)),
      y: Math.max(0, Math.min(1, y)),
    };
  }

  _fallbackSize() {
    return this.getFallbackSize ? this.getFallbackSize() : null;
  }

  _canSendInput() {
    if (!this.isActive() || !this.windowFocused || !this.nativeForeground) return false;
    if (typeof document !== 'undefined') {
      if (document.hidden) return false;
      if (typeof document.hasFocus === 'function' && !document.hasFocus()) return false;
    }
    return true;
  }

  setNativeForeground(fg) {
    this.nativeForeground = Boolean(fg);
    if (!this.nativeForeground) {
      this.releaseAll();
      if (document.pointerLockElement === this.video) {
        try { document.exitPointerLock?.(); } catch {}
      }
    }
  }

  handleExternalKey(code, down) {
    if (!code) return;
    if (down) {
      if (!this._canSendInput()) return;
      this.pressedKeys.add(code);
      this.client.sendKey(code, true);
      return;
    }
    if (!this.pressedKeys.has(code) && !this._canSendInput()) return;
    this.pressedKeys.delete(code);
    this.client.sendKey(code, false);
  }

  _isSyntheticMouse() {
    return this.lastTouchTs > 0 && performance.now() - this.lastTouchTs < 600;
  }

  _clearPendingMove() {
    this._pendingMove = null;
    if (this._moveTimer) {
      clearTimeout(this._moveTimer);
      this._moveTimer = null;
    }
  }

  _clearPendingRel() {
    this._relDx = 0;
    this._relDy = 0;
    if (this._relTimer) {
      clearTimeout(this._relTimer);
      this._relTimer = null;
    }
    if (this._relRafId !== null) {
      cancelAnimationFrame(this._relRafId);
      this._relRafId = null;
    }
  }

  _flushRelMove() {
    if (this._relTimer) {
      clearTimeout(this._relTimer);
      this._relTimer = null;
    }
    if (this._relRafId !== null) {
      cancelAnimationFrame(this._relRafId);
      this._relRafId = null;
    }
    const dx = this._relDx;
    const dy = this._relDy;
    this._relDx = 0;
    this._relDy = 0;
    if ((dx !== 0 || dy !== 0) && this._canSendInput() && this.pointerLocked) {
      this.client.sendMouseRel(dx, dy);
    }
  }

  _queueRelMove(dx, dy) {
    this._relDx += dx || 0;
    this._relDy += dy || 0;
    if (this._relTimer !== null || this._relRafId !== null) return;
    this._relTimer = setTimeout(() => {
      this._relTimer = null;
      this._flushRelMove();
    }, 6);
    if (typeof requestAnimationFrame === 'function') {
      this._relRafId = requestAnimationFrame(() => {
        this._relRafId = null;
        this._flushRelMove();
      });
    }
  }

  _flushMove() {
    if (this._moveTimer) {
      clearTimeout(this._moveTimer);
      this._moveTimer = null;
    }
    if (!this._pendingMove || !this._canSendInput() || this.pointerLocked) {
      this._pendingMove = null;
      return;
    }
    const pt = this._pendingMove;
    this._pendingMove = null;
    this.lastMoveTs = performance.now();
    this.client.sendMouseAbs(pt.x, pt.y);
  }

  _scheduleMoveFlush(x, y) {
    this._pendingMove = { x, y };
    if (this._moveTimer) return;
    const elapsed = performance.now() - this.lastMoveTs;
    const wait = Math.max(1, Math.ceil(8 - elapsed));
    this._moveTimer = setTimeout(() => this._flushMove(), wait);
  }

  _bind() {
    const v = this.video;
    const sig = { signal: this._abort.signal };

    const invalidateBox = () => this._invalidateBoxCache();
    window.addEventListener('resize', invalidateBox, sig);
    window.addEventListener('scroll', invalidateBox, { passive: true, capture: true, signal: this._abort.signal });
    document.addEventListener('fullscreenchange', invalidateBox, sig);
    v.addEventListener('loadedmetadata', invalidateBox, sig);
    v.addEventListener('resize', invalidateBox, sig);
    if (typeof ResizeObserver !== 'undefined') {
      this._resizeObserver = new ResizeObserver(invalidateBox);
      this._resizeObserver.observe(v);
    }

    if (!this.disableMouse) {
      window.addEventListener('touchstart', () => {
        this.lastTouchTs = performance.now();
      }, { passive: true, signal: this._abort.signal });

      v.addEventListener('contextmenu', (e) => {
        if (this._canSendInput()) e.preventDefault();
      }, sig);

      v.addEventListener('mouseenter', (e) => {
        if (!this._canSendInput() || this._isSyntheticMouse() || this.pointerLocked) return;
        this._invalidateBoxCache();
        const pt = this._getNormCoordsCached(e.clientX, e.clientY);
        if (pt) {
          this._clearPendingMove();
          this.lastMoveTs = performance.now();
          this.client.sendMouseAbs(pt.x, pt.y);
        }
      }, sig);

      v.addEventListener('mousemove', (e) => {
        if (!this._canSendInput() || this._isSyntheticMouse()) return;
        if (this.pointerLocked) {
          this._clearPendingMove();
          this._queueRelMove(e.movementX, e.movementY);
          return;
        }
        const pt = this._getNormCoordsCached(e.clientX, e.clientY);
        if (!pt) return;
        const now = performance.now();
        if (now - this.lastMoveTs < 8) {
          this._scheduleMoveFlush(pt.x, pt.y);
          return;
        }
        this._clearPendingMove();
        this.lastMoveTs = now;
        this.client.sendMouseAbs(pt.x, pt.y);
      }, sig);

      v.addEventListener('mousedown', (e) => {
        if (!this._canSendInput() || this._isSyntheticMouse()) return;
        e.preventDefault();
        this._clearPendingMove();
        this._flushRelMove();
        this.pressedButtons.add(e.button);
        if (this.pointerLocked) {
          this.client.sendMouseBtn(e.button, true);
          return;
        }
        const pt = this._getNormCoordsCached(e.clientX, e.clientY);
        this.client.sendMouseBtn(e.button, true, pt?.x, pt?.y);
      }, sig);

      window.addEventListener('mouseup', (e) => {
        if (this._isSyntheticMouse()) return;
        if (!this.pressedButtons.has(e.button)) return;
        this._clearPendingMove();
        this._flushRelMove();
        this.pressedButtons.delete(e.button);
        if (this.pointerLocked) {
          this.client.sendMouseBtn(e.button, false);
          return;
        }
        const pt = this._getNormCoordsCached(e.clientX, e.clientY);
        this.client.sendMouseBtn(e.button, false, pt?.x, pt?.y);
      }, sig);

      v.addEventListener('wheel', (e) => {
        if (!this._canSendInput()) return;
        e.preventDefault();
        this._flushRelMove();
        const dy = e.deltaY > 0 ? -120 : e.deltaY < 0 ? 120 : 0;
        const dx = e.deltaX > 0 ? 120 : e.deltaX < 0 ? -120 : 0;
        this.client.sendMouseWheel(dx, dy);
      }, { passive: false, signal: this._abort.signal });
    }

    document.addEventListener('pointerlockchange', () => {
      this._clearPendingMove();
      this._flushRelMove();
      this.pointerLocked = document.pointerLockElement === this.video;
    }, sig);

    window.addEventListener('keydown', (e) => {
      if (!this._canSendInput() || this._isTypingInInput(e.target)) return;
      if ((e.code === 'MetaLeft' || e.code === 'MetaRight') && this.shouldIgnoreMetaKeys?.()) return;
      e.preventDefault();
      if ((e.ctrlKey || e.metaKey) && e.code === 'KeyV' && this.onBeforePaste && !e.repeat) {
        const code = e.code;
        this.pressedKeys.add(code);
        Promise.race([
          Promise.resolve(this.onBeforePaste()).catch(() => {}),
          new Promise((r) => setTimeout(r, 120)),
        ]).finally(() => {
          if (this._destroyed) return;
          if (!this._canSendInput()) {
            this.pressedKeys.delete(code);
            return;
          }
          if (this.pressedKeys.has(code)) {
            this.client.sendKey(code, true);
          } else {
            // User already released V before clipboard read settled; send a clean tap to avoid stuck key.
            this.client.sendKey(code, true);
            this.client.sendKey(code, false);
          }
        });
        return;
      }
      this.pressedKeys.add(e.code);
      this.client.sendKey(e.code, true);
    }, sig);

    window.addEventListener('keyup', (e) => {
      if (!this.pressedKeys.has(e.code) && (!this._canSendInput() || this._isTypingInInput(e.target))) return;
      e.preventDefault();
      this.pressedKeys.delete(e.code);
      this.client.sendKey(e.code, false);
    }, sig);

    window.addEventListener('focus', () => {
      this.windowFocused = true;
    }, sig);

    window.addEventListener('blur', () => {
      this.windowFocused = false;
      this.releaseAll();
      if (document.pointerLockElement === this.video) {
        try { document.exitPointerLock?.(); } catch {}
      }
    }, sig);

    document.addEventListener('visibilitychange', () => {
      if (document.hidden) {
        this.windowFocused = false;
        this.releaseAll();
      }
    }, sig);
  }

  releaseAll() {
    this._clearPendingMove();
    this._clearPendingRel();
    for (const code of this.pressedKeys) {
      this.client.sendKey(code, false);
    }
    this.pressedKeys.clear();
    for (const btn of this.pressedButtons) {
      this.client.sendMouseBtn(btn, false);
    }
    this.pressedButtons.clear();
  }

  destroy() {
    this._destroyed = true;
    this.releaseAll();
    if (this._resizeObserver) {
      this._resizeObserver.disconnect();
      this._resizeObserver = null;
    }
    this._cachedBox = null;
    this._abort.abort();
  }

  _isTypingInInput(target) {
    if (!target) return false;
    const tag = target.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || Boolean(target.isContentEditable);
  }

  togglePointerLock() {
    if (document.pointerLockElement === this.video) {
      document.exitPointerLock();
    } else if (this.video.requestPointerLock) {
      this.video.requestPointerLock();
    }
  }
}
