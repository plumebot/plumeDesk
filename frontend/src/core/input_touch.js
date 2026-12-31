// Mobile touch (trackpad / direct touch), Wake Lock, and virtual gamepad overlay.
import { getVideoNormCoords } from './input_pc.js';

export class TouchInputController {
  constructor(video, cursorEl, client, isActiveFn) {
    this.video = video;
    this.cursorEl = cursorEl;
    this.client = client;
    this.isActive = isActiveFn;
    this.mode = 'trackpad'; // 'trackpad' | 'direct'
    this.wakeLock = null;

    this.cursorX = window.innerWidth / 2;
    this.cursorY = window.innerHeight / 2;

    this.touches = new Map();
    this.touchStartTs = 0;
    this.lastTapTs = 0;
    this.moved = false;
    this.dragging = false;
    this.twoFingerScrolled = false;
    this.lastTwoY = 0;

    this._bindTouch();
  }

  setMode(mode) {
    this.mode = mode;
    if (mode === 'trackpad') {
      this.cursorEl.classList.remove('hidden');
      this._updateCursor();
    } else {
      this.cursorEl.classList.add('hidden');
    }
  }

  setCursorShape(shape) {
    this.cursorEl.classList.remove('cursor-text', 'cursor-pointer', 'cursor-none');
    if (shape === 'text') {
      this.cursorEl.classList.add('cursor-text');
    } else if (shape === 'pointer') {
      this.cursorEl.classList.add('cursor-pointer');
    } else if (shape === 'none') {
      this.cursorEl.classList.add('cursor-none');
    }
  }

  async requestWakeLock() {
    try {
      if ('wakeLock' in navigator && !this.wakeLock) {
        this.wakeLock = await navigator.wakeLock.request('screen');
        this.wakeLock.addEventListener('release', () => {
          this.wakeLock = null;
        });
      }
    } catch {}
  }

  releaseWakeLock() {
    if (this.wakeLock) {
      this.wakeLock.release().catch(() => {});
      this.wakeLock = null;
    }
  }

  _updateCursor() {
    this.cursorX = Math.max(0, Math.min(window.innerWidth, this.cursorX));
    this.cursorY = Math.max(0, Math.min(window.innerHeight, this.cursorY));
    this.cursorEl.style.left = `${this.cursorX}px`;
    this.cursorEl.style.top = `${this.cursorY}px`;
  }

  _bindTouch() {
    const v = this.video;

    v.addEventListener('touchstart', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();
      for (const t of e.changedTouches) {
        this.touches.set(t.identifier, { x: t.clientX, y: t.clientY });
      }
      this.touchStartTs = performance.now();
      this.moved = false;

      if (e.touches.length === 2) {
        this.twoFingerScrolled = false;
        this.lastTwoY = (e.touches[0].clientY + e.touches[1].clientY) / 2;
      } else if (e.touches.length === 1) {
        const t = e.touches[0];
        if (this.mode === 'direct') {
          const pt = getVideoNormCoords(v, t.clientX, t.clientY);
          if (pt) {
            this.client.sendMouseAbs(pt.x, pt.y);
            this.client.sendMouseBtn(0, true, pt.x, pt.y);
          }
        } else if (performance.now() - this.lastTapTs < 260) {
          this.dragging = true;
          this.client.sendMouseBtn(0, true);
        }
      }
    }, { passive: false });

    v.addEventListener('touchmove', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();

      if (e.touches.length === 2) {
        const curY = (e.touches[0].clientY + e.touches[1].clientY) / 2;
        const dy = curY - this.lastTwoY;
        if (Math.abs(dy) > 10) {
          this.twoFingerScrolled = true;
          this.client.sendMouseWheel(0, dy > 0 ? 120 : -120);
          this.lastTwoY = curY;
        }
        return;
      }

      if (e.touches.length === 1) {
        const t = e.touches[0];
        const prev = this.touches.get(t.identifier);
        if (!prev) return;
        const dx = t.clientX - prev.x;
        const dy = t.clientY - prev.y;
        if (Math.abs(dx) > 2 || Math.abs(dy) > 2) this.moved = true;
        this.touches.set(t.identifier, { x: t.clientX, y: t.clientY });

        if (this.mode === 'direct') {
          const pt = getVideoNormCoords(v, t.clientX, t.clientY);
          if (pt) this.client.sendMouseAbs(pt.x, pt.y);
        } else {
          const sens = 1.45;
          this.cursorX += dx * sens;
          this.cursorY += dy * sens;
          this._updateCursor();
          this.client.sendMouseRel(dx * sens, dy * sens);
        }
      }
    }, { passive: false });

    v.addEventListener('touchend', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();

      const wasCount = this.touches.size;
      for (const t of e.changedTouches) {
        this.touches.delete(t.identifier);
      }

      const dur = performance.now() - this.touchStartTs;

      if (this.mode === 'direct') {
        if (e.touches.length === 0) {
          this.client.sendMouseBtn(0, false);
        }
        return;
      }

      if (this.dragging && e.touches.length === 0) {
        this.dragging = false;
        this.client.sendMouseBtn(0, false);
        return;
      }

      if (wasCount === 2 && !this.twoFingerScrolled && dur < 280) {
        this.client.sendMouseBtn(2, true);
        setTimeout(() => this.client.sendMouseBtn(2, false), 40);
      } else if (wasCount === 1 && !this.moved && dur < 260) {
        this.lastTapTs = performance.now();
        this.client.sendMouseBtn(0, true);
        setTimeout(() => this.client.sendMouseBtn(0, false), 40);
      }
    }, { passive: false });

    v.addEventListener('touchcancel', () => {
      this.touches.clear();
      if (this.dragging) {
        this.dragging = false;
        this.client.sendMouseBtn(0, false);
      }
    });
  }
}
