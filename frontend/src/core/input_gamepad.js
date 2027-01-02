// Physical Gamepad API controller -> Xbox 360 (XUSB) binary frames (opcode 0x04).

const XUSB_BTN = {
  A: 0x1000,
  B: 0x2000,
  X: 0x4000,
  Y: 0x8000,
  LB: 0x0100,
  RB: 0x0200,
  BACK: 0x0020,
  START: 0x0010,
  L3: 0x0040,
  R3: 0x0080,
  UP: 0x0001,
  DOWN: 0x0002,
  LEFT: 0x0004,
  RIGHT: 0x0008,
  GUIDE: 0x0400,
};

// W3C Standard Gamepad button index -> XUSB bitmask.
const W3C_BUTTON_MAP = [
  [0, XUSB_BTN.A],
  [1, XUSB_BTN.B],
  [2, XUSB_BTN.X],
  [3, XUSB_BTN.Y],
  [4, XUSB_BTN.LB],
  [5, XUSB_BTN.RB],
  [8, XUSB_BTN.BACK],
  [9, XUSB_BTN.START],
  [10, XUSB_BTN.L3],
  [11, XUSB_BTN.R3],
  [12, XUSB_BTN.UP],
  [13, XUSB_BTN.DOWN],
  [14, XUSB_BTN.LEFT],
  [15, XUSB_BTN.RIGHT],
  [16, XUSB_BTN.GUIDE],
];

const MAX_SLOTS = 4;
const DEADZONE = 0.06;
const POLL_INTERVAL_MS = 16; // ~60 Hz

function applyDeadzone(v) {
  const n = Number(v) || 0;
  if (Math.abs(n) < DEADZONE) return 0;
  const sign = n < 0 ? -1 : 1;
  const scaled = (Math.abs(n) - DEADZONE) / (1 - DEADZONE);
  return Math.max(-1, Math.min(1, sign * scaled));
}

function toI16(v) {
  const c = applyDeadzone(v);
  if (c <= -1) return -32768;
  if (c >= 1) return 32767;
  return Math.round(c * 32767);
}

function toTriggerU8(btn) {
  if (!btn) return 0;
  const val = typeof btn.value === 'number' ? btn.value : (btn.pressed ? 1 : 0);
  return Math.max(0, Math.min(255, Math.round(val * 255)));
}

export class PhysicalGamepadController {
  constructor(client, isActiveFn, callbacks = {}) {
    this.client = client;
    this.isActiveFn = isActiveFn;
    this.onStateChange = callbacks.onStateChange;
    this.enabled = true;
    this.rafId = null;
    this.lastPollTime = 0;
    this.lastState = new Map(); // slot -> string key
    this.slotByPadIdx = new Map(); // browser gamepad.index -> virtual slot (0..3)
    this.connectedNames = [];

    this._onConnect = (ev) => {
      this._refreshConnected();
      if (ev.gamepad) {
        this.onStateChange?.({
          count: this.connectedNames.length,
          names: [...this.connectedNames],
          event: 'connected',
          name: ev.gamepad.id,
        });
      }
      if (this.enabled) {
        this._ensureLoop();
      }
    };

    this._onDisconnect = (ev) => {
      if (ev.gamepad && this.slotByPadIdx.has(ev.gamepad.index)) {
        const slot = this.slotByPadIdx.get(ev.gamepad.index);
        this.slotByPadIdx.delete(ev.gamepad.index);
        this._disconnectSlot(slot);
      }
      this._refreshConnected();
      this.onStateChange?.({
        count: this.connectedNames.length,
        names: [...this.connectedNames],
        event: 'disconnected',
        name: ev.gamepad?.id || '',
      });
      if (this.connectedNames.length === 0) {
        this._stopLoop();
      }
    };

    window.addEventListener('gamepadconnected', this._onConnect);
    window.addEventListener('gamepaddisconnected', this._onDisconnect);
    this._refreshConnected();
    if (this.enabled && this.connectedNames.length > 0) {
      this._ensureLoop();
    }
  }

  setEnabled(enabled) {
    this.enabled = Boolean(enabled);
    if (!this.enabled) {
      this.resetAll();
      this._stopLoop();
    } else {
      this._refreshConnected();
      if (this.connectedNames.length > 0) {
        this._ensureLoop();
      }
    }
  }

  _refreshConnected() {
    const pads = navigator.getGamepads?.() || [];
    const names = [];
    for (const gp of pads) {
      if (gp && gp.connected) {
        names.push(gp.id || 'Gamepad');
      }
    }
    this.connectedNames = names;
  }

  _stopLoop() {
    if (this.rafId !== null) {
      cancelAnimationFrame(this.rafId);
      this.rafId = null;
    }
  }

  _ensureLoop() {
    if (this.rafId !== null) return;
    const tick = (now) => {
      this.rafId = null;
      if (!this.enabled) return;
      if (now - this.lastPollTime >= POLL_INTERVAL_MS) {
        this.lastPollTime = now;
        this._pollOnce();
      }
      if (this.enabled && (this.connectedNames.length > 0 || this.lastState.size > 0)) {
        this.rafId = requestAnimationFrame(tick);
      }
    };
    this.rafId = requestAnimationFrame(tick);
  }

  _pollOnce() {
    if (!this.enabled) {
      if (this.lastState.size > 0) this.resetAll();
      return;
    }
    if (!this.isActiveFn()) {
      if (this.lastState.size > 0) this.zeroAll();
      return;
    }
    if (!this.client.inputDC || this.client.inputDC.readyState !== 'open') {
      return;
    }
    const pads = navigator.getGamepads?.();
    if (!pads) return;

    const seenSlots = new Set();
    const usedSlots = new Set(this.slotByPadIdx.values());

    for (let i = 0; i < pads.length; i++) {
      const gp = pads[i];
      if (!gp || !gp.connected) continue;

      let slot = this.slotByPadIdx.get(gp.index);
      if (slot === undefined) {
        for (let cand = 0; cand < MAX_SLOTS; cand++) {
          if (!usedSlots.has(cand)) {
            slot = cand;
            usedSlots.add(cand);
            this.slotByPadIdx.set(gp.index, slot);
            break;
          }
        }
      }
      if (slot === undefined) continue;
      seenSlots.add(slot);

      let buttons = 0;
      for (const [idx, mask] of W3C_BUTTON_MAP) {
        if (gp.buttons[idx]?.pressed) {
          buttons |= mask;
        }
      }
      const lt = toTriggerU8(gp.buttons[6]);
      const rt = toTriggerU8(gp.buttons[7]);
      const lx = toI16(gp.axes[0]);
      // W3C Gamepad Y axis is +1 down, XUSB thumbstick Y axis is +32767 up.
      const ly = toI16(-(gp.axes[1] || 0));
      const rx = toI16(gp.axes[2]);
      const ry = toI16(-(gp.axes[3] || 0));

      const sig = `${buttons}|${lt}|${rt}|${lx}|${ly}|${rx}|${ry}`;
      if (this.lastState.get(slot) !== sig) {
        this.lastState.set(slot, sig);
        this.client.sendGamepadState(slot, buttons, lt, rt, lx, ly, rx, ry);
      }
    }

    for (const activeSlot of [...this.lastState.keys()]) {
      if (!seenSlots.has(activeSlot)) {
        this._disconnectSlot(activeSlot);
      }
    }
    if (seenSlots.size === 0 && this.lastState.size === 0) {
      this.connectedNames = [];
      this._stopLoop();
    }
  }

  _disconnectSlot(slot) {
    this.lastState.delete(slot);
    this.client.sendGamepadState(slot, 0, 0, 0, 0, 0, 0, 0);
    this.client.sendCtrl({ type: 'gamepad_disconnect', gamepad_index: slot });
  }

  zeroAll() {
    const zeroSig = '0|0|0|0|0|0|0';
    for (const [slot, sig] of this.lastState.entries()) {
      if (sig !== zeroSig) {
        this.lastState.set(slot, zeroSig);
        this.client.sendGamepadState(slot, 0, 0, 0, 0, 0, 0, 0);
      }
    }
  }

  resetAll() {
    for (const slot of [...this.lastState.keys()]) {
      this._disconnectSlot(slot);
    }
    this.lastState.clear();
  }

  destroy() {
    this.resetAll();
    this._stopLoop();
    window.removeEventListener('gamepadconnected', this._onConnect);
    window.removeEventListener('gamepaddisconnected', this._onDisconnect);
  }
}
