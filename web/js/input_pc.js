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
    this._bind();
  }

  _bind() {
    const v = this.video;

    v.addEventListener('contextmenu', (e) => {
      if (this.isActive()) e.preventDefault();
    });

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
    });

    v.addEventListener('mousedown', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();
      if (this.pointerLocked) {
        this.client.sendMouseBtn(e.button, true);
        return;
      }
      const pt = getVideoNormCoords(v, e.clientX, e.clientY);
      this.client.sendMouseBtn(e.button, true, pt?.x, pt?.y);
    });

    v.addEventListener('mouseup', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();
      if (this.pointerLocked) {
        this.client.sendMouseBtn(e.button, false);
        return;
      }
      const pt = getVideoNormCoords(v, e.clientX, e.clientY);
      this.client.sendMouseBtn(e.button, false, pt?.x, pt?.y);
    });

    v.addEventListener('wheel', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();
      const dy = e.deltaY > 0 ? -120 : e.deltaY < 0 ? 120 : 0;
      const dx = e.deltaX > 0 ? 120 : e.deltaX < 0 ? -120 : 0;
      this.client.sendMouseWheel(dx, dy);
    }, { passive: false });

    document.addEventListener('pointerlockchange', () => {
      this.pointerLocked = document.pointerLockElement === this.video;
    });

    window.addEventListener('keydown', (e) => {
      if (!this.isActive() || this._isTypingInInput(e.target)) return;
      if ((e.ctrlKey || e.metaKey) && e.code === 'KeyV' && this.onBeforePaste) {
        this.onBeforePaste();
      }
      e.preventDefault();
      this.client.sendKey(e.code, true);
    });

    window.addEventListener('keyup', (e) => {
      if (!this.isActive() || this._isTypingInInput(e.target)) return;
      e.preventDefault();
      this.client.sendKey(e.code, false);
    });
  }

  _isTypingInInput(target) {
    if (!target) return false;
    const tag = target.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
  }

  togglePointerLock() {
    if (document.pointerLockElement === this.video) {
      document.exitPointerLock();
    } else if (this.video.requestPointerLock) {
      this.video.requestPointerLock();
    }
  }
}
