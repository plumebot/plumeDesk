// Customizable mobile virtual gamepad with multi-touch joystick, camera swipe zone, macros, and localStorage profiles.

const STORAGE_KEY = 'plumedesk_gamepad_profiles_v1';

function clone(obj) {
  return JSON.parse(JSON.stringify(obj));
}

const ALLOWED_SHAPES = new Set(['circle', 'square', 'pill', 'diamond']);

function inferDefaultShape(kind, label) {
  if (kind === 'macro') return 'pill';
  const text = String(label || '');
  if (text.length >= 4) return 'pill';
  return 'circle';
}

function defaultProfiles() {
  return [
    {
      id: 'fps_default',
      name: 'FPS / 动作默认',
      camEnabled: true,
      camSens: 1.4,
      items: [
        { id: 'joy_wasd', kind: 'joystick', label: 'WASD', x: 13, y: 74, scale: 1.0, opacity: 0.85 },
        { id: 'btn_esc', kind: 'key', label: 'Esc', code: 'Escape', shape: 'pill', x: 8, y: 18, scale: 0.85, opacity: 0.72 },
        { id: 'btn_shift', kind: 'key', label: 'Shift', code: 'ShiftLeft', shape: 'pill', x: 75, y: 58, scale: 0.92, opacity: 0.82 },
        { id: 'btn_e', kind: 'key', label: 'E', code: 'KeyE', shape: 'circle', x: 85, y: 58, scale: 0.95, opacity: 0.82 },
        { id: 'btn_f', kind: 'key', label: 'F', code: 'KeyF', shape: 'diamond', x: 93, y: 58, scale: 0.95, opacity: 0.82 },
        { id: 'btn_r', kind: 'key', label: 'R', code: 'KeyR', shape: 'circle', x: 76, y: 74, scale: 0.95, opacity: 0.82 },
        { id: 'btn_space', kind: 'key', label: 'Space', code: 'Space', shape: 'pill', x: 88, y: 74, scale: 1.0, opacity: 0.84 },
        { id: 'btn_lmb', kind: 'mouse', label: 'LMB', mouse: 0, shape: 'circle', x: 79, y: 88, scale: 1.05, opacity: 0.88 },
        { id: 'btn_rmb', kind: 'mouse', label: 'RMB', mouse: 2, shape: 'square', x: 91, y: 88, scale: 0.95, opacity: 0.86 },
      ],
    },
    {
      id: 'moba_rpg',
      name: 'MOBA / RPG 快捷',
      camEnabled: false,
      camSens: 1.2,
      items: [
        { id: 'joy_wasd', kind: 'joystick', label: 'WASD', x: 13, y: 74, scale: 1.0, opacity: 0.85 },
        { id: 'btn_q', kind: 'key', label: 'Q', code: 'KeyQ', shape: 'circle', x: 72, y: 66, scale: 0.95, opacity: 0.82 },
        { id: 'btn_w', kind: 'key', label: 'W', code: 'KeyW', shape: 'circle', x: 80, y: 56, scale: 0.95, opacity: 0.82 },
        { id: 'btn_e', kind: 'key', label: 'E', code: 'KeyE', shape: 'circle', x: 88, y: 50, scale: 0.95, opacity: 0.82 },
        { id: 'btn_r', kind: 'key', label: 'R', code: 'KeyR', shape: 'diamond', x: 94, y: 64, scale: 1.05, opacity: 0.88 },
        { id: 'btn_1', kind: 'key', label: '1', code: 'Digit1', shape: 'square', x: 70, y: 84, scale: 0.85, opacity: 0.78 },
        { id: 'btn_2', kind: 'key', label: '2', code: 'Digit2', shape: 'square', x: 78, y: 84, scale: 0.85, opacity: 0.78 },
        { id: 'btn_3', kind: 'key', label: '3', code: 'Digit3', shape: 'square', x: 86, y: 84, scale: 0.85, opacity: 0.78 },
        { id: 'btn_macro', kind: 'macro', label: 'Ctrl+1', macro: 'ControlLeft+Digit1', shape: 'pill', x: 94, y: 84, scale: 0.85, opacity: 0.82 },
      ],
    },
  ];
}

export class VirtualGamepadManager {
  constructor(overlayEl, editorBarEl, client, onToast, onChange) {
    this.overlayEl = overlayEl;
    this.editorBarEl = editorBarEl;
    this.client = client;
    this.onToast = onToast || (() => {});
    this.onChange = typeof onChange === 'function' ? onChange : null;

    this.visible = false;
    this.editing = false;
    this.selectedId = null;

    this.profiles = this._loadProfiles();
    this.activeProfileId = this.profiles[0]?.id || 'fps_default';

    this.activeWASD = { KeyW: false, KeyA: false, KeyS: false, KeyD: false };
    this.activeReleases = new Set();
    this.pendingTapReleases = new Set();
    this.camTouchId = null;
    this.camLast = { x: 0, y: 0 };

    this._initCameraZone();
    if (this.editorBarEl) {
      this._bindEditorBar();
    }
    this.render();
  }

  _sanitizeProfiles(raw) {
    if (!Array.isArray(raw)) return [];
    const allowedKinds = new Set(['joystick', 'key', 'mouse', 'macro']);
    const safeIdRe = /^[A-Za-z0-9_-]{1,48}$/;
    const clamp = (v, min, max, fallback) => {
      const n = Number(v);
      return Number.isFinite(n) ? Math.max(min, Math.min(max, n)) : fallback;
    };
    const out = [];
    for (let pi = 0; pi < raw.length && out.length < 20; pi++) {
      const p = raw[pi];
      if (!p || typeof p !== 'object' || !Array.isArray(p.items)) continue;
      const pid = typeof p.id === 'string' && safeIdRe.test(p.id) ? p.id : `prof_${Date.now().toString(36)}_${pi}`;
      const pname = String(p.name || `方案 ${out.length + 1}`).slice(0, 32);
      const camEnabled = typeof p.camEnabled === 'boolean' ? p.camEnabled : true;
      const camSens = clamp(p.camSens, 0.5, 3.0, 1.4);
      const items = [];
      for (let ii = 0; ii < p.items.length && items.length < 40; ii++) {
        const it = p.items[ii];
        if (!it || typeof it !== 'object') continue;
        const kind = allowedKinds.has(it.kind) ? it.kind : null;
        if (!kind) continue;
        const id = typeof it.id === 'string' && safeIdRe.test(it.id) ? it.id : `item_${Date.now().toString(36)}_${pi}_${ii}`;
        const label = String(it.label ?? (kind === 'joystick' ? 'WASD' : 'Key')).slice(0, 16);
        const clean = {
          id,
          kind,
          label,
          x: clamp(it.x, 4, 96, 50),
          y: clamp(it.y, 8, 95, 50),
          scale: clamp(it.scale, 0.6, 1.8, 1.0),
          opacity: clamp(it.opacity, 0.2, 1.0, 0.85),
        };
        if (kind !== 'joystick') {
          clean.shape = ALLOWED_SHAPES.has(it.shape) ? it.shape : inferDefaultShape(kind, label);
        }
        if (kind === 'key') {
          clean.code = typeof it.code === 'string' ? it.code.slice(0, 64) : 'KeyG';
        } else if (kind === 'mouse') {
          clean.mouse = Math.max(0, Math.min(2, Math.trunc(Number(it.mouse) || 0)));
        } else if (kind === 'macro') {
          clean.macro = typeof it.macro === 'string' ? it.macro.slice(0, 128) : 'ControlLeft+KeyC';
          clean.triggerMode = it.triggerMode === 'tap' ? 'tap' : 'hold';
        }
        items.push(clean);
      }
      if (items.length > 0) {
        out.push({ id: pid, name: pname, camEnabled, camSens, items });
      }
    }
    return out;
  }

  _loadProfiles() {
    try {
      const raw = localStorage.getItem(STORAGE_KEY);
      if (raw) {
        const sanitized = this._sanitizeProfiles(JSON.parse(raw));
        if (sanitized.length > 0) return sanitized;
      }
    } catch {}
    return defaultProfiles();
  }

  _saveProfiles() {
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(this.profiles));
    } catch {}
  }

  getActiveProfile() {
    return this.profiles.find((p) => p.id === this.activeProfileId) || this.profiles[0];
  }

  setVisible(on) {
    this.visible = Boolean(on);
    this.overlayEl.classList.toggle('hidden', !this.visible);
    if (!this.visible) {
      this.setEditing(false);
      this.releaseAll();
    }
  }

  setEditing(on) {
    this.editing = Boolean(on);
    this.overlayEl.classList.toggle('editing', this.editing);
    if (this.editorBarEl) {
      this.editorBarEl.classList.toggle('hidden', !this.editing);
    }
    if (this.editing) {
      this.releaseAll();
      this._syncEditorControls();
    } else {
      this.selectedId = null;
      this._saveProfiles();
    }
    this.render();
  }

  getSnapshot() {
    const prof = this.getActiveProfile();
    const sel = this._getSelectedItem();
    return {
      profiles: this.profiles.map((p) => ({ id: p.id, name: p.name })),
      activeProfileId: this.activeProfileId,
      camEnabled: prof ? prof.camEnabled !== false : true,
      camSens: prof ? Number(prof.camSens ?? 1.4) : 1.4,
      selected: sel
        ? {
            id: sel.id,
            kind: sel.kind,
            label: sel.label,
            shape: sel.kind === 'joystick' ? null : (sel.shape || inferDefaultShape(sel.kind, sel.label)),
            scale: Number(sel.scale ?? 1),
            opacity: Number(sel.opacity ?? 0.85),
          }
        : null,
    };
  }

  _emitChange() {
    this.onChange?.(this.getSnapshot());
  }

  setProfile(profileId) {
    if (!this.profiles.some((p) => p.id === profileId)) return;
    this.activeProfileId = profileId;
    this.selectedId = null;
    this.render();
  }

  createProfile(name) {
    const trimmed = String(name || '').trim();
    if (!trimmed) return;
    const cur = clone(this.getActiveProfile());
    cur.id = `custom_${Date.now().toString(36)}`;
    cur.name = trimmed.slice(0, 32);
    this.profiles.push(cur);
    this.activeProfileId = cur.id;
    this.selectedId = null;
    this._saveProfiles();
    this.render();
  }

  deleteProfile() {
    if (this.profiles.length <= 1) {
      this.onToast('至少保留一个方案');
      return;
    }
    this.profiles = this.profiles.filter((p) => p.id !== this.activeProfileId);
    this.activeProfileId = this.profiles[0].id;
    this.selectedId = null;
    this._saveProfiles();
    this.render();
  }

  resetProfiles() {
    this.profiles = defaultProfiles();
    this.activeProfileId = this.profiles[0].id;
    this.selectedId = null;
    this._saveProfiles();
    this.render();
    this.onToast('已恢复默认键位');
  }

  addItem(spec) {
    const prof = this.getActiveProfile();
    if (!prof || !spec) return;
    const kind = spec.kind === 'mouse' || spec.kind === 'macro' ? spec.kind : 'key';
    const label = String(spec.label || 'Key').slice(0, 16);
    const shape = ALLOWED_SHAPES.has(spec.shape) ? spec.shape : inferDefaultShape(kind, label);
    const item = {
      id: `item_${Date.now().toString(36)}_${Math.floor(Math.random() * 1000)}`,
      kind,
      label,
      shape,
      x: 50,
      y: 50,
      scale: 1.0,
      opacity: 0.88,
    };
    if (kind === 'key') item.code = String(spec.code || 'KeyE').slice(0, 64);
    else if (kind === 'mouse') item.mouse = Math.max(0, Math.min(2, Math.trunc(Number(spec.mouse) || 0)));
    else if (kind === 'macro') {
      item.macro = String(spec.macro || 'ControlLeft+KeyC').slice(0, 128);
      item.triggerMode = spec.triggerMode === 'tap' ? 'tap' : 'hold';
    }
    prof.items.push(item);
    this.selectedId = item.id;
    this._saveProfiles();
    this.render();
  }

  updateSelectedItem(patch) {
    const item = this._getSelectedItem();
    if (!item || !patch) return;
    if (typeof patch.scale === 'number' && Number.isFinite(patch.scale)) {
      item.scale = Math.max(0.6, Math.min(1.8, patch.scale));
    }
    if (typeof patch.opacity === 'number' && Number.isFinite(patch.opacity)) {
      item.opacity = Math.max(0.2, Math.min(1.0, patch.opacity));
    }
    if (item.kind !== 'joystick' && typeof patch.shape === 'string' && ALLOWED_SHAPES.has(patch.shape)) {
      item.shape = patch.shape;
    }
    this._saveProfiles();
    this.render();
  }

  deleteSelectedItem() {
    if (!this.selectedId) return;
    const prof = this.getActiveProfile();
    if (!prof) return;
    prof.items = prof.items.filter((i) => i.id !== this.selectedId);
    this.selectedId = null;
    this._saveProfiles();
    this.render();
  }

  setCamEnabled(on) {
    const prof = this.getActiveProfile();
    if (!prof) return;
    prof.camEnabled = Boolean(on);
    this._syncCameraZone();
    this._saveProfiles();
    this._emitChange();
  }

  setCamSens(val) {
    const prof = this.getActiveProfile();
    if (!prof) return;
    const n = Number(val);
    if (!Number.isFinite(n)) return;
    prof.camSens = Math.max(0.5, Math.min(3.0, Number(n.toFixed(1))));
    this._saveProfiles();
    this._emitChange();
  }

  _syncCameraZone() {
    if (!this.camZone) return;
    const prof = this.getActiveProfile();
    const enabled = prof ? prof.camEnabled !== false : true;
    this.camZone.classList.toggle('disabled', !enabled);
  }

  releaseAll() {
    for (const k of Object.keys(this.activeWASD)) {
      if (this.activeWASD[k]) {
        this.activeWASD[k] = false;
        this.client.sendKey(k, false);
      }
    }
    for (const fn of this.activeReleases) {
      try { fn(); } catch {}
    }
    this.activeReleases.clear();
    for (const fn of [...this.pendingTapReleases]) {
      try { fn(); } catch {}
    }
    this.pendingTapReleases.clear();
    this.camTouchId = null;
  }

  _initCameraZone() {
    const cam = document.createElement('div');
    cam.className = 'pad-camera-zone';
    cam.id = 'pad-camera-zone';
    this.overlayEl.appendChild(cam);
    this.camZone = cam;

    cam.addEventListener('touchstart', (e) => {
      const prof = this.getActiveProfile();
      if (!this.visible || this.editing || (prof && prof.camEnabled === false)) return;
      if (this.camTouchId !== null) return;
      const t = e.changedTouches[0];
      if (!t) return;
      e.preventDefault();
      this.camTouchId = t.identifier;
      this.camLast = { x: t.clientX, y: t.clientY };
    }, { passive: false });

    cam.addEventListener('touchmove', (e) => {
      const prof = this.getActiveProfile();
      if (!this.visible || this.editing || this.camTouchId === null || (prof && prof.camEnabled === false)) return;
      for (const t of e.changedTouches) {
        if (t.identifier !== this.camTouchId) continue;
        e.preventDefault();
        const sens = prof?.camSens || 1.4;
        const dx = (t.clientX - this.camLast.x) * sens;
        const dy = (t.clientY - this.camLast.y) * sens;
        this.camLast = { x: t.clientX, y: t.clientY };
        this.client.sendMouseRel(dx, dy);
      }
    }, { passive: false });

    const endCam = (e) => {
      for (const t of e.changedTouches) {
        if (t.identifier === this.camTouchId) {
          this.camTouchId = null;
        }
      }
    };
    cam.addEventListener('touchend', endCam);
    cam.addEventListener('touchcancel', endCam);

    this.itemsLayer = document.createElement('div');
    this.itemsLayer.className = 'pad-items-layer';
    this.overlayEl.appendChild(this.itemsLayer);
  }

  render() {
    const prof = this.getActiveProfile();
    if (!prof) return;
    this._syncCameraZone();

    this.itemsLayer.innerHTML = '';
    for (const item of prof.items) {
      const el = item.kind === 'joystick' ? this._buildJoystick(item) : this._buildButton(item);
      el.style.left = `${item.x}%`;
      el.style.top = `${item.y}%`;
      el.style.opacity = String(item.opacity ?? 0.85);
      el.style.transform = `translate(-50%, -50%) scale(${item.scale ?? 1})`;
      el.dataset.id = item.id;
      if (this.editing && item.id === this.selectedId) {
        el.classList.add('selected');
      }
      if (this.editing) {
        this._bindDragEdit(el, item);
      }
      this.itemsLayer.appendChild(el);
    }
    this._syncEditorControls();
  }

  _buildJoystick(item) {
    const wrap = document.createElement('div');
    wrap.className = 'pad-item pad-joystick-item';
    const ring = document.createElement('div');
    ring.className = 'pad-ring';
    const stick = document.createElement('div');
    stick.className = 'pad-stick';
    ring.appendChild(stick);
    const labelEl = document.createElement('span');
    labelEl.className = 'pad-label';
    labelEl.textContent = item.label || 'WASD';
    wrap.appendChild(ring);
    wrap.appendChild(labelEl);

    if (!this.editing) {
      let joyId = null;
      let originX = 0;
      let originY = 0;
      const maxR = 38;

      const setWASD = (k, down) => {
        if (this.activeWASD[k] === down) return;
        this.activeWASD[k] = down;
        this.client.sendKey(k, down);
      };
      const reset = () => {
        joyId = null;
        stick.style.transform = 'translate(0px, 0px)';
        setWASD('KeyW', false);
        setWASD('KeyA', false);
        setWASD('KeyS', false);
        setWASD('KeyD', false);
      };

      wrap.addEventListener('touchstart', (e) => {
        e.preventDefault();
        e.stopPropagation();
        const t = e.changedTouches[0];
        if (!t) return;
        joyId = t.identifier;
        const rect = ring.getBoundingClientRect();
        originX = rect.left + rect.width / 2;
        originY = rect.top + rect.height / 2;
      }, { passive: false });

      wrap.addEventListener('touchmove', (e) => {
        e.preventDefault();
        e.stopPropagation();
        for (const t of e.changedTouches) {
          if (t.identifier !== joyId) continue;
          let dx = t.clientX - originX;
          let dy = t.clientY - originY;
          const dist = Math.hypot(dx, dy);
          if (dist > maxR) {
            dx = (dx / dist) * maxR;
            dy = (dy / dist) * maxR;
          }
          stick.style.transform = `translate(${dx}px, ${dy}px)`;
          setWASD('KeyA', dx < -12);
          setWASD('KeyD', dx > 12);
          setWASD('KeyW', dy < -12);
          setWASD('KeyS', dy > 12);
        }
      }, { passive: false });

      wrap.addEventListener('touchend', (e) => {
        e.preventDefault();
        e.stopPropagation();
        for (const t of e.changedTouches) {
          if (t.identifier === joyId) {
            reset();
            break;
          }
        }
      }, { passive: false });
      wrap.addEventListener('touchcancel', (e) => {
        for (const t of e.changedTouches) {
          if (t.identifier === joyId) {
            reset();
            break;
          }
        }
      });
    }
    return wrap;
  }

  _buildButton(item) {
    const btn = document.createElement('button');
    btn.type = 'button';
    const shape = ALLOWED_SHAPES.has(item.shape) ? item.shape : inferDefaultShape(item.kind, item.label);
    btn.className = `pad-item pad-btn-float shape-${shape}`;
    if (item.kind === 'mouse') btn.classList.add('accent');
    if (item.kind === 'macro') btn.classList.add('macro');
    const inner = document.createElement('span');
    inner.textContent = item.label || item.code || '?';
    btn.appendChild(inner);

    if (!this.editing) {
      const activeIds = new Set();
      let isDown = false;
      const sendToken = (tok, down) => {
        if (tok.startsWith('mouse:')) {
          const btnIdx = Math.max(0, Math.min(2, Math.trunc(Number(tok.slice(6)) || 0)));
          this.client.sendMouseBtn(btnIdx, down);
        } else {
          this.client.sendKey(tok, down);
        }
      };
      const sendPress = (down) => {
        if (item.kind === 'key' && item.code) {
          this.client.sendKey(item.code, down);
        } else if (item.kind === 'mouse' && typeof item.mouse === 'number') {
          this.client.sendMouseBtn(item.mouse, down);
        } else if (item.kind === 'macro' && item.macro) {
          const keys = item.macro.split('+').map((s) => s.trim()).filter(Boolean);
          const ordered = down ? keys : [...keys].reverse();
          for (const k of ordered) {
            sendToken(k, down);
          }
        }
      };
      const isTapMacro = item.kind === 'macro' && item.triggerMode === 'tap';
      let tapTimer = null;
      let tapKeys = [];
      const flushTapRelease = () => {
        if (tapTimer !== null) {
          clearTimeout(tapTimer);
          tapTimer = null;
        }
        this.pendingTapReleases.delete(flushTapRelease);
        if (tapKeys.length > 0) {
          const keysToRelease = tapKeys;
          tapKeys = [];
          for (const k of [...keysToRelease].reverse()) sendToken(k, false);
        }
      };
      const triggerTapMacro = () => {
        const keys = (item.macro || '').split('+').map((s) => s.trim()).filter(Boolean);
        if (keys.length === 0) return;
        flushTapRelease();
        tapKeys = keys;
        for (const k of keys) sendToken(k, true);
        this.pendingTapReleases.add(flushTapRelease);
        tapTimer = setTimeout(() => {
          flushTapRelease();
        }, 50);
      };
      const releaseBtn = () => {
        activeIds.clear();
        btn.classList.remove('active');
        if (isDown) {
          isDown = false;
          if (!isTapMacro) sendPress(false);
        }
        this.activeReleases.delete(releaseBtn);
      };

      btn.addEventListener('touchstart', (e) => {
        e.preventDefault();
        e.stopPropagation();
        for (const t of e.changedTouches) activeIds.add(t.identifier);
        btn.classList.add('active');
        if (!isDown) {
          isDown = true;
          this.activeReleases.add(releaseBtn);
          if (isTapMacro) triggerTapMacro();
          else sendPress(true);
        }
      }, { passive: false });

      const onEnd = (e) => {
        e.preventDefault();
        e.stopPropagation();
        for (const t of e.changedTouches) activeIds.delete(t.identifier);
        if (activeIds.size === 0) {
          releaseBtn();
        }
      };
      btn.addEventListener('touchend', onEnd, { passive: false });
      btn.addEventListener('touchcancel', onEnd, { passive: false });

      btn.addEventListener('mousedown', (e) => {
        e.preventDefault();
        e.stopPropagation();
        btn.classList.add('active');
        if (!isDown) {
          isDown = true;
          this.activeReleases.add(releaseBtn);
          if (isTapMacro) triggerTapMacro();
          else sendPress(true);
        }
      });
      btn.addEventListener('mouseup', (e) => {
        e.preventDefault();
        e.stopPropagation();
        releaseBtn();
      });
      btn.addEventListener('mouseleave', () => {
        if (isDown) {
          releaseBtn();
        }
      });
    }
    return btn;
  }

  _bindDragEdit(el, item) {
    let dragging = false;
    const onMove = (clientX, clientY) => {
      const rect = this.overlayEl.getBoundingClientRect();
      const w = rect.width || window.innerWidth;
      const h = rect.height || window.innerHeight;
      item.x = Math.max(4, Math.min(96, Number((((clientX - rect.left) / w) * 100).toFixed(1))));
      item.y = Math.max(8, Math.min(95, Number((((clientY - rect.top) / h) * 100).toFixed(1))));
      el.style.left = `${item.x}%`;
      el.style.top = `${item.y}%`;
    };

    el.addEventListener('pointerdown', (e) => {
      e.preventDefault();
      e.stopPropagation();
      dragging = true;
      this.selectedId = item.id;
      this.itemsLayer.querySelectorAll('.pad-item').forEach((n) => n.classList.toggle('selected', n === el));
      this._syncEditorControls();
      el.setPointerCapture?.(e.pointerId);
    });
    el.addEventListener('pointermove', (e) => {
      if (!dragging) return;
      e.preventDefault();
      onMove(e.clientX, e.clientY);
    });
    el.addEventListener('pointerup', () => {
      if (!dragging) return;
      dragging = false;
      this._saveProfiles();
    });
  }

  _bindEditorBar() {
    const bar = this.editorBarEl;
    if (!bar) return;
    const $b = (id) => bar.querySelector(`#${id}`);
    const on = (id, ev, fn) => {
      const el = $b(id);
      if (el) el.addEventListener(ev, fn);
    };

    on('pad-profile-select', 'change', (e) => {
      this.activeProfileId = e.target.value;
      this.selectedId = null;
      this.render();
    });

    on('pad-profile-new', 'click', () => {
      const name = prompt('输入新键位方案名称：', `自定义方案 ${this.profiles.length + 1}`);
      if (!name) return;
      const cur = clone(this.getActiveProfile());
      cur.id = `custom_${Date.now().toString(36)}`;
      cur.name = name.trim();
      this.profiles.push(cur);
      this.activeProfileId = cur.id;
      this._saveProfiles();
      this.render();
    });

    on('pad-profile-del', 'click', () => {
      if (this.profiles.length <= 1) {
        this.onToast('至少保留一个方案');
        return;
      }
      this.profiles = this.profiles.filter((p) => p.id !== this.activeProfileId);
      this.activeProfileId = this.profiles[0].id;
      this.selectedId = null;
      this._saveProfiles();
      this.render();
    });

    on('pad-profile-reset', 'click', () => {
      this.profiles = defaultProfiles();
      this.activeProfileId = this.profiles[0].id;
      this.selectedId = null;
      this._saveProfiles();
      this.render();
      this.onToast('已恢复默认键位');
    });

    on('pad-export-btn', 'click', () => {
      const data = JSON.stringify(this.profiles, null, 2);
      const blob = new Blob([data], { type: 'application/json' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = 'plumedesk-gamepad-profiles.json';
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 2000);
    });

    on('pad-import-input', 'change', async (e) => {
      const file = e.target.files?.[0];
      e.target.value = '';
      if (!file) return;
      try {
        const sanitized = this._sanitizeProfiles(JSON.parse(await file.text()));
        if (sanitized.length > 0) {
          this.profiles = sanitized;
          this.activeProfileId = sanitized[0].id;
          this._saveProfiles();
          this.render();
          this.onToast('已导入键位方案');
        } else {
          this.onToast('未找到有效的键位方案');
        }
      } catch {
        this.onToast('JSON 文件格式错误');
      }
    });

    on('pad-add-btn', 'click', () => {
      const form = $b('pad-add-form');
      if (form) form.classList.toggle('hidden');
    });

    on('pad-add-confirm', 'click', () => {
      const kind = $b('pad-add-kind')?.value || 'key';
      const label = $b('pad-add-label')?.value.trim() || 'Key';
      const bind = $b('pad-add-bind')?.value.trim() || '';
      const item = {
        id: `item_${Date.now().toString(36)}`,
        kind,
        label,
        x: 50,
        y: 50,
        scale: 1.0,
        opacity: 0.85,
      };
      if (kind === 'key') item.code = bind || 'KeyG';
      else if (kind === 'mouse') item.mouse = Number(bind) || 0;
      else if (kind === 'macro') item.macro = bind || 'ControlLeft+KeyC';
      const prof = this.getActiveProfile();
      prof.items.push(item);
      this.selectedId = item.id;
      const form = $b('pad-add-form');
      if (form) form.classList.add('hidden');
      this._saveProfiles();
      this.render();
    });

    on('pad-item-scale', 'input', (e) => {
      const item = this._getSelectedItem();
      if (!item) return;
      item.scale = Number(e.target.value);
      const el = Array.from(this.itemsLayer.children).find((n) => n.dataset.id === item.id);
      if (el) el.style.transform = `translate(-50%, -50%) scale(${item.scale})`;
      this._saveProfiles();
    });

    on('pad-item-opacity', 'input', (e) => {
      const item = this._getSelectedItem();
      if (!item) return;
      item.opacity = Number(e.target.value);
      const el = Array.from(this.itemsLayer.children).find((n) => n.dataset.id === item.id);
      if (el) el.style.opacity = String(item.opacity);
      this._saveProfiles();
    });

    on('pad-cam-sens', 'input', (e) => {
      const prof = this.getActiveProfile();
      if (!prof) return;
      prof.camSens = Number(e.target.value);
      this._saveProfiles();
    });

    on('pad-item-del', 'click', () => {
      if (!this.selectedId) return;
      const prof = this.getActiveProfile();
      prof.items = prof.items.filter((i) => i.id !== this.selectedId);
      this.selectedId = null;
      this._saveProfiles();
      this.render();
    });

    on('pad-edit-done', 'click', () => {
      this.setEditing(false);
      this.onToast('键位布局已保存');
    });
  }

  _getSelectedItem() {
    if (!this.selectedId) return null;
    return this.getActiveProfile()?.items.find((i) => i.id === this.selectedId) || null;
  }

  _syncEditorControls() {
    this._emitChange();
    const bar = this.editorBarEl;
    if (!bar) return;
    const $b = (id) => bar.querySelector(`#${id}`);
    const sel = $b('pad-profile-select');
    if (sel) {
      sel.innerHTML = '';
      for (const p of this.profiles) {
        const opt = document.createElement('option');
        opt.value = p.id;
        opt.textContent = p.name;
        sel.appendChild(opt);
      }
      sel.value = this.activeProfileId;
    }

    const prof = this.getActiveProfile();
    const camSens = $b('pad-cam-sens');
    if (prof && camSens) {
      camSens.value = String(prof.camSens ?? 1.4);
    }

    const item = this._getSelectedItem();
    const selName = $b('pad-selected-name');
    if (selName) selName.textContent = item ? `已选: ${item.label}` : '点选控件可调整';
    const scaleEl = $b('pad-item-scale');
    const opacityEl = $b('pad-item-opacity');
    const delEl = $b('pad-item-del');
    if (scaleEl) scaleEl.disabled = !item;
    if (opacityEl) opacityEl.disabled = !item;
    if (delEl) delEl.disabled = !item;
    if (item) {
      if (scaleEl) scaleEl.value = String(item.scale ?? 1);
      if (opacityEl) opacityEl.value = String(item.opacity ?? 0.85);
    }
  }
}
