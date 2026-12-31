// PC keyboard, mouse (absolute & pointer-lock relative) input mapping.

export function getVideoNormCoords(video, clientX, clientY) {
  const rect = video.getBoundingClientRect();
  if (rect.width === 0 || rect.height === 0) return null;

  const vw = video.videoWidth || rect.width;
  const vh = video.videoHeight || rect.height;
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

  const x = (clientX - rect.left - offX) / drawW;
  const y = (clientY - rect.top - offY) / drawH;
  return {
    x: Math.max(0, Math.min(1, x)),
    y: Math.max(0, Math.min(1, y)),
  };
}

export class PCInputController {
  constructor(video, client, isActiveFn, opts = {}) {
    this.video = video;
    this.client = client;
    this.isActive = isActiveFn;
    this.onBeforePaste = opts.onBeforePaste || null;
    this.pointerLocked = false;
    this.lastMoveTs = 0;
    this.pressedKeys = new Set();
    this.pressedButtons = new Set();
    this._abort = new AbortController();
    this._bind();
  }

  _bind() {
    const v = this.video;
    const sig = { signal: this._abort.signal };

    v.addEventListener('contextmenu', (e) => {
      if (this.isActive()) e.preventDefault();
    }, sig);

    v.addEventListener('mousemove', (e) => {
      if (!this.isActive()) return;
      if (this.pointerLocked) {
        this.client.sendMouseRel(e.movementX, e.movementY);
        return;
      }
      const now = performance.now();
      if (now - this.lastMoveTs < 8) return; // ~125Hz cap
      this.lastMoveTs = now;
      const pt = getVideoNormCoords(v, e.clientX, e.clientY);
      if (pt) this.client.sendMouseAbs(pt.x, pt.y);
    }, sig);

    v.addEventListener('mousedown', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();
      this.pressedButtons.add(e.button);
      if (this.pointerLocked) {
        this.client.sendMouseBtn(e.button, true);
        return;
      }
      const pt = getVideoNormCoords(v, e.clientX, e.clientY);
      this.client.sendMouseBtn(e.button, true, pt?.x, pt?.y);
    }, sig);

    window.addEventListener('mouseup', (e) => {
      if (!this.pressedButtons.has(e.button) && !this.isActive()) return;
      this.pressedButtons.delete(e.button);
      if (this.pointerLocked) {
        this.client.sendMouseBtn(e.button, false);
        return;
      }
      const pt = getVideoNormCoords(v, e.clientX, e.clientY);
      this.client.sendMouseBtn(e.button, false, pt?.x, pt?.y);
    }, sig);

    v.addEventListener('wheel', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();
      const dy = e.deltaY > 0 ? -120 : e.deltaY < 0 ? 120 : 0;
      const dx = e.deltaX > 0 ? 120 : e.deltaX < 0 ? -120 : 0;
      this.client.sendMouseWheel(dx, dy);
    }, { passive: false, signal: this._abort.signal });

    document.addEventListener('pointerlockchange', () => {
      this.pointerLocked = document.pointerLockElement === this.video;
    }, sig);

    window.addEventListener('keydown', (e) => {
      if (!this.isActive() || this._isTypingInInput(e.target)) return;
      e.preventDefault();
      if ((e.ctrlKey || e.metaKey) && e.code === 'KeyV' && this.onBeforePaste && !e.repeat) {
        const code = e.code;
        this.pressedKeys.add(code);
        Promise.race([
          Promise.resolve(this.onBeforePaste()).catch(() => {}),
          new Promise((r) => setTimeout(r, 120)),
        ]).finally(() => {
          this.client.sendKey(code, true);
        });
        return;
      }
      this.pressedKeys.add(e.code);
      this.client.sendKey(e.code, true);
    }, sig);

    window.addEventListener('keyup', (e) => {
      if (!this.pressedKeys.has(e.code) && (!this.isActive() || this._isTypingInInput(e.target))) return;
      e.preventDefault();
      this.pressedKeys.delete(e.code);
      this.client.sendKey(e.code, false);
    }, sig);

    window.addEventListener('blur', () => this.releaseAll(), sig);
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) this.releaseAll();
    }, sig);
  }

  releaseAll() {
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
    this.releaseAll();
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
