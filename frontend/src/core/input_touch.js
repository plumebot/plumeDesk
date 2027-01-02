// UU-style mobile touch controller: normalized virtual cursor synced via sendMouseAbs,
// single-finger move/tap/double-tap/double-tap-drag, two-finger right-click/wheel/pinch-zoom,
// and viewport panning (including free pan when the on-screen keyboard is open).
import { getVideoDrawBox, getVideoNormCoords, videoNormToClient } from './input_pc.js';

const MIN_ZOOM = 1;
const MAX_ZOOM = 3.5;

function clamp(val, min, max) {
  return Math.max(min, Math.min(max, val));
}

function getTouchDist(t0, t1) {
  return Math.hypot(t1.clientX - t0.clientX, t1.clientY - t0.clientY);
}

function getTouchCenter(t0, t1) {
  return {
    x: (t0.clientX + t1.clientX) / 2,
    y: (t0.clientY + t1.clientY) / 2,
  };
}

export class TouchInputController {
  constructor(touchTarget, video, cursorEl, client, isActiveFn, opts = {}) {
    this.touchTarget = touchTarget;
    this.video = video;
    this.cursorEl = cursorEl;
    this.client = client;
    this.isActive = isActiveFn;
    this.opts = opts;

    this.mode = 'trackpad'; // 'trackpad' | 'direct'
    this.sensitivity = opts.sensitivity || 1.25;
    this.getFallbackSize = opts.getFallbackSize || null;
    this.wakeLock = null;
    this.wakeWanted = false;

    // Normalized remote cursor position [0..1]
    this.normX = 0.5;
    this.normY = 0.5;
    this.cursorShape = 'default';
    this._lastSendTs = 0;
    this._lastLocalInputTs = 0;
    this._moveFlushTimer = null;
    this._pendingRemoteCursor = null;
    this._remoteSyncTimer = null;
    this._resizeObserver = null;
    this._cachedDrawBox = null;
    this._cachedDrawVW = 0;
    this._cachedDrawVH = 0;
    this._cachedOverlayRect = null;
    this._cachedStageRect = null;
    this._viewportRafId = null;
    this._clickTimers = new Set();

    // Viewport transform state
    this.zoom = 1;
    this.panX = 0;
    this.panY = 0;
    this.freePan = false;
    this.extraBottomPx = 0;

    // Active touch gesture state
    this.touches = new Map();
    this.gestureStartTs = 0;
    this.gestureMoved = false;
    this.maxTouches = 0;
    this.singleStartPos = null;
    this.lastTapTs = 0;
    this.lastTapNormX = 0.5;
    this.lastTapNormY = 0.5;

    // Double-tap / drag state
    this.secondTapArmed = false;
    this.doubleDragging = false;
    this.dragLocked = false;
    this.directDown = false;
    this.directMoved = false;
    this.panningSingle = false;

    // Two-finger state
    this.twoStartDist = 0;
    this.twoStartZoom = 1;
    this.twoPrevCenter = null;
    this.twoScrolled = false;
    this.twoPinched = false;
    this.wheelAccumY = 0;
    this.wheelAccumX = 0;
    this.twoTapNorm = null;

    this._abort = new AbortController();
    this._bindTouch();
  }

  _getPanMode() {
    return Boolean(this.opts.getPanMode?.());
  }

  _notifyViewport() {
    this.opts.onViewportChange?.({
      zoom: this.zoom,
      panX: this.panX,
      panY: this.panY,
    });
  }

  _notifyFeedback(x, y, kind) {
    this.opts.onClickFeedback?.({ x, y, kind });
  }

  _fallbackSize() {
    return this.getFallbackSize ? this.getFallbackSize() : null;
  }

  _invalidateLayoutCache(keepStage = false) {
    this._cachedDrawBox = null;
    if (!keepStage) {
      this._cachedOverlayRect = null;
      this._cachedStageRect = null;
    }
  }

  _getStageRectCached() {
    if (!this._cachedStageRect && this.touchTarget) {
      this._cachedStageRect = this.touchTarget.getBoundingClientRect();
    }
    return this._cachedStageRect;
  }

  _getDrawBoxCached() {
    const v = this.video;
    if (!v) return null;
    const vw = v.videoWidth || 0;
    const vh = v.videoHeight || 0;
    if (vw === 0 || vh === 0) {
      return getVideoDrawBox(v, this._fallbackSize());
    }
    if (!this._cachedDrawBox || this._cachedDrawVW !== vw || this._cachedDrawVH !== vh) {
      this._cachedDrawBox = getVideoDrawBox(v, this._fallbackSize());
      this._cachedDrawVW = vw;
      this._cachedDrawVH = vh;
    }
    return this._cachedDrawBox;
  }

  _clientToOverlay(pt) {
    if (!pt) return null;
    if (!this._cachedOverlayRect) {
      const container = this.cursorEl?.parentElement || this.cursorEl?.offsetParent;
      this._cachedOverlayRect = container?.getBoundingClientRect?.() || null;
    }
    const parentRect = this._cachedOverlayRect;
    if (!parentRect) return pt;
    return {
      x: pt.x - parentRect.left,
      y: pt.y - parentRect.top,
    };
  }

  _getUnscaledDrawBox() {
    const stageRect = this._getStageRectCached();
    const fb = this._fallbackSize();
    const vw =
      this.video?.videoWidth ||
      (fb && fb.width > 0 ? fb.width : 0) ||
      stageRect?.width ||
      window.innerWidth;
    const vh =
      this.video?.videoHeight ||
      (fb && fb.height > 0 ? fb.height : 0) ||
      stageRect?.height ||
      window.innerHeight;
    const sw = stageRect?.width || window.innerWidth;
    const sh = stageRect?.height || window.innerHeight;
    const videoAspect = vw / vh;
    const stageAspect = sw / sh;
    if (videoAspect > stageAspect) {
      const drawW = sw;
      const drawH = sw / videoAspect;
      return { width: drawW, height: drawH, stageW: sw, stageH: sh };
    }
    const drawH = sh;
    const drawW = sh * videoAspect;
    return { width: drawW, height: drawH, stageW: sw, stageH: sh };
  }

  _clampPan(zoom, panX, panY) {
    const box = this._getUnscaledDrawBox();
    const scaledW = box.width * zoom;
    const scaledH = box.height * zoom;

    const maxX = Math.max(0, (scaledW - box.stageW) / 2);
    const maxYDown = Math.max(0, (scaledH - box.stageH) / 2);
    const extraUp = this.freePan ? Math.max(0, this.extraBottomPx) : 0;
    const maxYUp = Math.max(0, (scaledH - box.stageH) / 2) + extraUp;

    const freeMarginX = this.freePan ? Math.max(0, (box.width * 0.25) * (zoom > 1 ? 0.5 : 1)) : 0;
    const freeMarginY = this.freePan ? Math.max(0, box.height * 0.2) : 0;

    return {
      panX: clamp(panX, -(maxX + freeMarginX), maxX + freeMarginX),
      panY: clamp(panY, -(maxYUp + freeMarginY), maxYDown + freeMarginY),
    };
  }

  setViewport(zoom, panX, panY) {
    const z = clamp(Number(zoom) || 1, MIN_ZOOM, MAX_ZOOM);
    const clamped = this._clampPan(z, Number(panX) || 0, Number(panY) || 0);
    this.zoom = Number(z.toFixed(3));
    this.panX = Math.round(clamped.panX * 10) / 10;
    this.panY = Math.round(clamped.panY * 10) / 10;
    this._invalidateLayoutCache(true);
    this._notifyViewport();
    this.syncCursorPosition();
    if (this._viewportRafId !== null) {
      cancelAnimationFrame(this._viewportRafId);
    }
    this._viewportRafId = requestAnimationFrame(() => {
      this._viewportRafId = null;
      this._invalidateLayoutCache(true);
      this.syncCursorPosition();
    });
  }

  panBy(dx, dy) {
    this.setViewport(this.zoom, this.panX + dx, this.panY + dy);
  }

  zoomBy(factor) {
    const nextZoom = clamp(this.zoom * factor, MIN_ZOOM, MAX_ZOOM);
    const ratio = nextZoom / Math.max(0.01, this.zoom);
    this.setViewport(nextZoom, this.panX * ratio, this.panY * ratio);
  }

  resetViewport() {
    this.setViewport(1, 0, 0);
  }

  setFreePan(enabled, extraBottomPx = 0) {
    this.freePan = Boolean(enabled);
    this.extraBottomPx = Math.max(0, Number(extraBottomPx) || 0);
    this.setViewport(this.zoom, this.panX, this.panY);
  }

  focusCursorInVisibleArea(visibleHeight) {
    const stageRect = this.touchTarget?.getBoundingClientRect();
    if (!stageRect) return;
    const visH = clamp(visibleHeight, 80, stageRect.height);
    const pt = videoNormToClient(this.video, this.normX, this.normY, this._fallbackSize());
    if (!pt) return;
    const relY = pt.y - stageRect.top;
    const margin = Math.min(44, visH * 0.2);
    const targetMin = margin;
    const targetMax = visH - margin;
    let dy = 0;
    if (relY > targetMax) {
      dy = visH * 0.45 - relY;
    } else if (relY < targetMin) {
      dy = targetMin - relY;
    }
    if (Math.abs(dy) > 2) {
      this.setViewport(this.zoom, this.panX, this.panY + dy);
    }
  }

  _notifyCursorState() {
    this.opts.onCursorStateChange?.({
      visible: this.mode === 'trackpad',
      shape: this.cursorShape,
      dragging: this.dragLocked || this.doubleDragging,
    });
  }

  setMode(mode) {
    this.mode = mode === 'direct' ? 'direct' : 'trackpad';
    if (this.opts.onCursorStateChange) {
      this._notifyCursorState();
      if (this.mode === 'trackpad') {
        this.syncCursorPosition();
      }
      return;
    }
    if (this.cursorEl) {
      if (this.mode === 'trackpad') {
        this.cursorEl.classList.remove('hidden');
        this.syncCursorPosition();
      } else {
        this.cursorEl.classList.add('hidden');
      }
    }
  }

  setCursorShape(shape) {
    this.cursorShape = shape || 'default';
    if (this.opts.onCursorStateChange) {
      this._notifyCursorState();
      return;
    }
    if (!this.cursorEl) return;
    this.cursorEl.classList.remove('cursor-text', 'cursor-pointer', 'cursor-none');
    if (shape === 'text') {
      this.cursorEl.classList.add('cursor-text');
    } else if (shape === 'pointer') {
      this.cursorEl.classList.add('cursor-pointer');
    } else if (shape === 'none') {
      this.cursorEl.classList.add('cursor-none');
    }
  }

  _clearRemoteSync() {
    if (this._remoteSyncTimer) {
      clearTimeout(this._remoteSyncTimer);
      this._remoteSyncTimer = null;
    }
  }

  _scheduleRemoteSync() {
    if (!this._pendingRemoteCursor) return;
    this._clearRemoteSync();
    const activeTouch = this.touches.size > 0 || this.doubleDragging || this.directDown;
    if (activeTouch) return;
    const elapsed = this._lastLocalInputTs > 0 ? performance.now() - this._lastLocalInputTs : Infinity;
    const wait = elapsed < 150 ? Math.max(10, Math.ceil(150 - elapsed)) : 0;
    this._remoteSyncTimer = setTimeout(() => {
      this._remoteSyncTimer = null;
      if (!this._pendingRemoteCursor) return;
      if (this.touches.size > 0 || this.doubleDragging || this.directDown) return;
      const now = performance.now();
      if (this._lastLocalInputTs > 0 && now - this._lastLocalInputTs < 150) {
        this._scheduleRemoteSync();
        return;
      }
      const pending = this._pendingRemoteCursor;
      this._pendingRemoteCursor = null;
      if (pending.ts >= this._lastLocalInputTs || now - this._lastLocalInputTs >= 150) {
        this.normX = pending.x;
        this.normY = pending.y;
        this.syncCursorPosition();
      }
    }, wait);
  }

  applyRemoteCursor(shape, normX, normY) {
    if (typeof shape === 'string' && shape.length > 0) {
      this.setCursorShape(shape);
    }
    if (typeof normX !== 'number' || typeof normY !== 'number') return;
    const x = clamp(normX, 0, 1);
    const y = clamp(normY, 0, 1);
    const activeTouch = this.touches.size > 0 || this.doubleDragging || this.directDown;
    const recentLocal = this._lastLocalInputTs > 0 && performance.now() - this._lastLocalInputTs < 150;
    if (activeTouch || recentLocal) {
      this._pendingRemoteCursor = { x, y, ts: performance.now() };
      if (!activeTouch) {
        this._scheduleRemoteSync();
      }
      return;
    }
    this._pendingRemoteCursor = null;
    this._clearRemoteSync();
    this.normX = x;
    this.normY = y;
    this.syncCursorPosition();
  }

  getCursorNorm() {
    return { x: this.normX, y: this.normY };
  }

  setCursorNorm(nx, ny, send = true, force = false) {
    this.normX = clamp(Number(nx), 0, 1);
    this.normY = clamp(Number(ny), 0, 1);
    this.syncCursorPosition();
    if (send) {
      this._sendCursorAbs(force);
    }
  }

  _clearMoveFlush() {
    if (this._moveFlushTimer) {
      clearTimeout(this._moveFlushTimer);
      this._moveFlushTimer = null;
    }
  }

  _flushPendingCursorAbs(reliable = false) {
    const hadTimer = Boolean(this._moveFlushTimer);
    if (!hadTimer && !reliable) return;
    this._clearMoveFlush();
    const now = performance.now();
    this._lastSendTs = now;
    this._lastLocalInputTs = now;
    this.client.sendMouseAbs(this.normX, this.normY);
    if (reliable) {
      this.client.sendMouseAbsReliable?.(this.normX, this.normY);
    }
  }

  _sendCursorAbs(force = false) {
    const now = performance.now();
    this._lastLocalInputTs = now;
    if (force || now - this._lastSendTs >= 8) {
      this._clearMoveFlush();
      this._lastSendTs = now;
      this.client.sendMouseAbs(this.normX, this.normY);
      return;
    }
    if (!this._moveFlushTimer) {
      const wait = Math.max(1, Math.ceil(8 - (now - this._lastSendTs)));
      this._moveFlushTimer = setTimeout(() => {
        this._moveFlushTimer = null;
        this._lastSendTs = performance.now();
        this.client.sendMouseAbs(this.normX, this.normY);
      }, wait);
    }
  }

  moveCursorByDelta(dx, dy, sensOverride) {
    const box = this._getDrawBoxCached();
    const w = box?.width || window.innerWidth;
    const h = box?.height || window.innerHeight;
    const sens = sensOverride ?? this.sensitivity;
    const nextX = this.normX + (dx * sens) / Math.max(1, w);
    const nextY = this.normY + (dy * sens) / Math.max(1, h);
    this.setCursorNorm(nextX, nextY, true, false);
  }

  syncCursorPosition() {
    if (!this.cursorEl || !this.video) return;
    const box = this._getDrawBoxCached();
    if (!box) return;
    const nx = Math.max(0, Math.min(1, this.normX));
    const ny = Math.max(0, Math.min(1, this.normY));
    const pt = this._clientToOverlay({
      x: box.left + nx * box.width,
      y: box.top + ny * box.height,
    });
    if (!pt) return;
    this.cursorEl.style.transform = `translate3d(${pt.x}px, ${pt.y}px, 0)`;
  }

  _cursorClientFeedback(kind) {
    const pt = this._clientToOverlay(videoNormToClient(this.video, this.normX, this.normY, this._fallbackSize()));
    if (pt) this._notifyFeedback(pt.x, pt.y, kind);
  }

  _scheduleClickTimer(fn, delayMs) {
    const timer = setTimeout(() => {
      this._clickTimers.delete(timer);
      fn();
    }, delayMs);
    this._clickTimers.add(timer);
  }

  _clearClickTimers() {
    for (const timer of this._clickTimers) {
      clearTimeout(timer);
    }
    this._clickTimers.clear();
  }

  sendLeftClick() {
    const x = this.normX;
    const y = this.normY;
    this._clearMoveFlush();
    this._lastLocalInputTs = performance.now();
    this.client.sendMouseAbs(x, y);
    this.client.sendMouseBtn(0, true, x, y);
    this._scheduleClickTimer(() => this.client.sendMouseBtn(0, false, x, y), 35);
    this._cursorClientFeedback('left');
  }

  sendDoubleClick() {
    const x = this.normX;
    const y = this.normY;
    this._clearMoveFlush();
    this._lastLocalInputTs = performance.now();
    this.client.sendMouseAbs(x, y);
    this.client.sendMouseBtn(0, true, x, y);
    this._scheduleClickTimer(() => this.client.sendMouseBtn(0, false, x, y), 30);
    this._scheduleClickTimer(() => this.client.sendMouseBtn(0, true, x, y), 80);
    this._scheduleClickTimer(() => this.client.sendMouseBtn(0, false, x, y), 115);
    this._cursorClientFeedback('double');
  }

  sendRightClick() {
    const x = this.normX;
    const y = this.normY;
    this._clearMoveFlush();
    this._lastLocalInputTs = performance.now();
    this.client.sendMouseAbs(x, y);
    this.client.sendMouseBtn(2, true, x, y);
    this._scheduleClickTimer(() => this.client.sendMouseBtn(2, false, x, y), 40);
    this._cursorClientFeedback('right');
  }

  sendMouseBtnAtCursor(button, down) {
    this._clearMoveFlush();
    this._lastLocalInputTs = performance.now();
    this.client.sendMouseAbs(this.normX, this.normY);
    this.client.sendMouseBtn(button, Boolean(down), this.normX, this.normY);
    if (down) {
      this._cursorClientFeedback(button === 2 ? 'right' : button === 1 ? 'middle' : 'left');
    }
  }

  setDragLock(locked) {
    const next = Boolean(locked);
    if (next === this.dragLocked) return;
    this.dragLocked = next;
    if (this.opts.onCursorStateChange) {
      this._notifyCursorState();
    } else {
      this.cursorEl?.classList.toggle('dragging', next);
    }
    this.sendMouseBtnAtCursor(0, next);
  }

  async requestWakeLock() {
    this.wakeWanted = true;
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
    this.wakeWanted = false;
    if (this.wakeLock) {
      this.wakeLock.release().catch(() => {});
      this.wakeLock = null;
    }
  }

  destroy() {
    this._clearMoveFlush();
    this._clearRemoteSync();
    this._clearClickTimers();
    if (this._viewportRafId !== null) {
      cancelAnimationFrame(this._viewportRafId);
      this._viewportRafId = null;
    }
    this._pendingRemoteCursor = null;
    if (this._resizeObserver) {
      this._resizeObserver.disconnect();
      this._resizeObserver = null;
    }
    this.releaseWakeLock();
    if (this.doubleDragging || this.directDown || this.dragLocked) {
      this.doubleDragging = false;
      this.directDown = false;
      this.dragLocked = false;
      if (this.opts.onCursorStateChange) {
        this._notifyCursorState();
      } else {
        this.cursorEl?.classList.remove('dragging');
      }
      this.client.sendMouseBtn(0, false);
    }
    this.touches.clear();
    this._abort.abort();
  }

  _bindTouch() {
    const target = this.touchTarget;
    const sig = { passive: false, signal: this._abort.signal };

    const onLayoutChange = () => {
      this._invalidateLayoutCache();
      this.syncCursorPosition();
    };
    window.addEventListener('resize', onLayoutChange, { signal: this._abort.signal });
    this.video?.addEventListener('loadedmetadata', onLayoutChange, { signal: this._abort.signal });
    this.video?.addEventListener('loadeddata', onLayoutChange, { signal: this._abort.signal });
    this.video?.addEventListener('playing', onLayoutChange, { signal: this._abort.signal });
    this.video?.addEventListener('resize', onLayoutChange, { signal: this._abort.signal });
    if (typeof ResizeObserver !== 'undefined') {
      this._resizeObserver = new ResizeObserver(onLayoutChange);
      if (this.touchTarget) this._resizeObserver.observe(this.touchTarget);
      if (this.video) this._resizeObserver.observe(this.video);
    }

    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && this.wakeWanted) {
        void this.requestWakeLock();
      }
    }, { signal: this._abort.signal });

    target.addEventListener('touchstart', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();

      const wasEmpty = this.touches.size === 0;
      for (const t of e.changedTouches) {
        this.touches.set(t.identifier, { x: t.clientX, y: t.clientY });
      }
      if (wasEmpty) {
        this.gestureStartTs = performance.now();
        this.gestureMoved = false;
        this.maxTouches = 0;
        this.twoScrolled = false;
        this.twoPinched = false;
        this.wheelAccumX = 0;
        this.wheelAccumY = 0;
        this.secondTapArmed = false;
        this.doubleDragging = false;
        this.directMoved = false;
        this.panningSingle = false;
      }
      if (e.touches.length > this.maxTouches) {
        this.maxTouches = e.touches.length;
      }

      if (e.touches.length === 2) {
        // Always release direct touch mouse-down when second finger arrives
        if (this.directDown) {
          this.directDown = false;
          this.client.sendMouseBtn(0, false);
        }
        this.secondTapArmed = false;
        this.panningSingle = false;
        const [t0, t1] = [e.touches[0], e.touches[1]];
        this.twoStartDist = getTouchDist(t0, t1);
        this.twoStartZoom = this.zoom;
        this.twoPrevCenter = getTouchCenter(t0, t1);
        this.twoTapNorm = getVideoNormCoords(this.video, this.twoPrevCenter.x, this.twoPrevCenter.y, this._fallbackSize());
        return;
      }

      if (e.touches.length === 1 && this.maxTouches === 1) {
        const t = e.touches[0];
        this.singleStartPos = { x: t.clientX, y: t.clientY };

        if (this._getPanMode()) {
          this.panningSingle = true;
          return;
        }

        if (this.mode === 'direct') {
          const pt = getVideoNormCoords(this.video, t.clientX, t.clientY, this._fallbackSize());
          if (pt) {
            this.normX = pt.x;
            this.normY = pt.y;
            this._lastLocalInputTs = performance.now();
            this.directDown = true;
            this.client.sendMouseAbs(pt.x, pt.y);
            this.client.sendMouseBtn(0, true, pt.x, pt.y);
          }
        } else {
          // Trackpad mode: detect potential double-tap / double-tap-drag
          const dt = performance.now() - this.lastTapTs;
          if (dt < 320 && !this.dragLocked) {
            this.secondTapArmed = true;
          }
        }
      }
    }, sig);

    target.addEventListener('touchmove', (e) => {
      if (!this.isActive()) return;
      e.preventDefault();

      if (e.touches.length === 2) {
        const [t0, t1] = [e.touches[0], e.touches[1]];
        const dist = getTouchDist(t0, t1);
        const center = getTouchCenter(t0, t1);
        const prevCenter = this.twoPrevCenter || center;
        const cdx = center.x - prevCenter.x;
        const cdy = center.y - prevCenter.y;
        const dDist = Math.abs(dist - this.twoStartDist);

        if (Math.abs(cdx) > 3 || Math.abs(cdy) > 3 || dDist > 8) {
          this.gestureMoved = true;
        }

        // Pinch to zoom
        if (dDist > 14 && this.twoStartDist > 10) {
          this.twoPinched = true;
          const nextZoom = clamp(this.twoStartZoom * (dist / this.twoStartDist), MIN_ZOOM, MAX_ZOOM);
          const ratio = nextZoom / Math.max(0.01, this.zoom);
          this.setViewport(nextZoom, this.panX * ratio + cdx, this.panY * ratio + cdy);
        } else if (this.twoPinched || this.zoom > 1.01 || this._getPanMode()) {
          // Pan viewport with two fingers when zoomed or in pan mode
          if (Math.abs(cdx) > 0.5 || Math.abs(cdy) > 0.5) {
            this.panBy(cdx, cdy);
          }
        } else {
          // Scroll wheel with two fingers at 1x zoom
          this.wheelAccumY += cdy;
          this.wheelAccumX += cdx;
          if (Math.abs(this.wheelAccumY) >= 14) {
            this.twoScrolled = true;
            const steps = Math.trunc(this.wheelAccumY / 14);
            this.wheelAccumY -= steps * 14;
            this.client.sendMouseWheel(0, clamp(steps * 45, -240, 240));
          }
          if (Math.abs(this.wheelAccumX) >= 18) {
            this.twoScrolled = true;
            const stepsX = Math.trunc(this.wheelAccumX / 18);
            this.wheelAccumX -= stepsX * 18;
            this.client.sendMouseWheel(clamp(-stepsX * 45, -240, 240), 0);
          }
        }

        this.twoPrevCenter = center;
        for (const t of e.changedTouches) {
          this.touches.set(t.identifier, { x: t.clientX, y: t.clientY });
        }
        return;
      }

      if (e.touches.length === 1 && this.maxTouches === 1) {
        const t = e.touches[0];
        const prev = this.touches.get(t.identifier);
        if (!prev) return;
        const dx = t.clientX - prev.x;
        const dy = t.clientY - prev.y;
        this.touches.set(t.identifier, { x: t.clientX, y: t.clientY });

        const startDist = this.singleStartPos
          ? Math.hypot(t.clientX - this.singleStartPos.x, t.clientY - this.singleStartPos.y)
          : Math.hypot(dx, dy);

        if (startDist > 5) {
          this.gestureMoved = true;
        }

        if (this.panningSingle) {
          if (this.gestureMoved) {
            this.panBy(dx, dy);
          }
          return;
        }

        if (this.mode === 'direct') {
          if (startDist > 5) this.directMoved = true;
          const pt = getVideoNormCoords(this.video, t.clientX, t.clientY, this._fallbackSize());
          if (pt) {
            this.normX = pt.x;
            this.normY = pt.y;
            this._sendCursorAbs(false);
          }
          return;
        }

        // Trackpad mode: double-tap then drag holds left mouse button
        if (this.secondTapArmed && !this.doubleDragging && startDist > 6) {
          this.doubleDragging = true;
          this.secondTapArmed = false;
          if (this.opts.onCursorStateChange) {
            this._notifyCursorState();
          } else {
            this.cursorEl?.classList.add('dragging');
          }
          this.client.sendMouseAbs(this.normX, this.normY);
          this.client.sendMouseBtn(0, true, this.normX, this.normY);
        }

        if (this.gestureMoved || this.doubleDragging) {
          this.moveCursorByDelta(dx, dy);
        }
      }
    }, sig);

    target.addEventListener('touchend', (e) => {
      for (const t of e.changedTouches) {
        this.touches.delete(t.identifier);
      }
      if (!this.isActive()) {
        if (e.touches.length === 0) {
          this.maxTouches = 0;
          this.secondTapArmed = false;
          this.panningSingle = false;
        }
        if (this.directDown || this.doubleDragging) {
          this.directDown = false;
          this.doubleDragging = false;
          if (this.opts.onCursorStateChange) {
            this._notifyCursorState();
          } else {
            this.cursorEl?.classList.remove('dragging');
          }
          this.client.sendMouseBtn(0, false);
        }
        return;
      }
      e.preventDefault();

      if (e.touches.length > 0) return;

      const movedCursor = !this.panningSingle && (this.gestureMoved || this.doubleDragging || this.directMoved);
      this._flushPendingCursorAbs(movedCursor);

      const dur = performance.now() - this.gestureStartTs;
      const peak = this.maxTouches;
      this.maxTouches = 0;

      try {
        // Single-finger pan mode (keyboard open)
        if (this.panningSingle) {
          this.panningSingle = false;
          if (!this.gestureMoved && dur < 300 && this.singleStartPos) {
            // Allow tapping an input box while in pan mode
            const pt = getVideoNormCoords(this.video, this.singleStartPos.x, this.singleStartPos.y, this._fallbackSize());
            if (pt) {
              this.setCursorNorm(pt.x, pt.y, true, true);
              this.sendLeftClick();
            }
          }
          return;
        }

        // Direct touch mode
        if (this.mode === 'direct') {
          if (this.directDown) {
            this.directDown = false;
            this.client.sendMouseBtn(0, false, this.normX, this.normY);
            if (!this.directMoved) {
              this._cursorClientFeedback('left');
            }
          }
          if (peak === 2 && !this.gestureMoved && !this.twoScrolled && !this.twoPinched && dur < 350) {
            if (this.twoTapNorm) {
              this.normX = this.twoTapNorm.x;
              this.normY = this.twoTapNorm.y;
            }
            this.sendRightClick();
          }
          return;
        }

        // Trackpad mode: release active double-tap drag
        if (this.doubleDragging) {
          this.doubleDragging = false;
          if (this.opts.onCursorStateChange) {
            this._notifyCursorState();
          } else {
            this.cursorEl?.classList.remove('dragging');
          }
          this.client.sendMouseBtn(0, false, this.normX, this.normY);
          return;
        }

        // Two-finger simultaneous tap -> right click at cursor
        if (peak === 2 && !this.gestureMoved && !this.twoScrolled && !this.twoPinched && dur < 350) {
          this.sendRightClick();
          return;
        }

        // Single-finger tap / double-tap -> left click / double left click at cursor
        if (peak === 1 && !this.gestureMoved && dur < 300) {
          if (this.secondTapArmed) {
            this.secondTapArmed = false;
            this.lastTapTs = 0;
            this.sendLeftClick();
            this._cursorClientFeedback('double');
          } else {
            this.lastTapTs = performance.now();
            this.lastTapNormX = this.normX;
            this.lastTapNormY = this.normY;
            this.sendLeftClick();
          }
        }
      } finally {
        if (this._pendingRemoteCursor) {
          this._scheduleRemoteSync();
        }
      }
    }, sig);

    target.addEventListener('touchcancel', () => {
      const movedCursor = !this.panningSingle && (this.gestureMoved || this.doubleDragging || this.directMoved);
      this._flushPendingCursorAbs(movedCursor);
      this.touches.clear();
      this.maxTouches = 0;
      this.secondTapArmed = false;
      this.panningSingle = false;
      if (this.doubleDragging || this.directDown) {
        this.doubleDragging = false;
        this.directDown = false;
        if (this.opts.onCursorStateChange) {
          this._notifyCursorState();
        } else {
          this.cursorEl?.classList.remove('dragging');
        }
        this.client.sendMouseBtn(0, false);
      }
      if (this._pendingRemoteCursor) {
        this._scheduleRemoteSync();
      }
    }, { signal: this._abort.signal });
  }
}
