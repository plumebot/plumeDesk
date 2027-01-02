<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount } from 'vue';
import { X } from 'lucide-vue-next';

const props = defineProps<{
  dragLocked: boolean;
}>();

const emit = defineEmits<{
  (e: 'close'): void;
  (e: 'move-delta', payload: { dx: number; dy: number }): void;
  (e: 'wheel', payload: { dx: number; dy: number }): void;
  (e: 'mouse-btn', payload: { button: number; down: boolean }): void;
  (e: 'left-click'): void;
  (e: 'double-click'): void;
  (e: 'right-click'): void;
  (e: 'toggle-drag-lock'): void;
}>();

const padEl = ref<HTMLElement | null>(null);
const posX = ref(0);
const posY = ref(0);
const leftPressed = ref(false);
const rightPressed = ref(false);
const middlePressed = ref(false);

// Prevent synthetic click firing right after touchend on the same button
let lastTouchDragLockTs = 0;
let lastTouchDoubleTs = 0;
let lastTouchCloseTs = 0;

// Floating window drag state
let draggingPanel = false;
let panelTouchId: number | null = null;
let panelStartX = 0;
let panelStartY = 0;
let panelOriginX = 0;
let panelOriginY = 0;

// Trackpad surface state
const surfaceTouches = new Map<number, { x: number; y: number }>();
let surfaceStartTs = 0;
let surfaceMoved = false;
let surfaceMaxTouches = 0;
let lastSurfaceTapTs = 0;

// Wheel strip state
let wheelTouchId: number | null = null;
let wheelStartY = 0;
let wheelLastY = 0;
let wheelAccum = 0;
let wheelMoved = false;
let wheelMouseDragging = false;

// Active window mouse drag listener cleanups
let cleanupDragMouse: (() => void) | null = null;
let cleanupWheelMouse: (() => void) | null = null;

function clampPanelPos(x: number, y: number) {
  const el = padEl.value;
  const w = el?.offsetWidth || 158;
  const h = el?.offsetHeight || 256;
  const maxX = Math.max(8, window.innerWidth - w - 8);
  const maxY = Math.max(8, window.innerHeight - h - 8);
  return {
    x: Math.max(8, Math.min(maxX, x)),
    y: Math.max(8, Math.min(maxY, y)),
  };
}

function initPosition() {
  const el = padEl.value;
  const w = el?.offsetWidth || 158;
  const h = el?.offsetHeight || 256;
  const p = clampPanelPos(window.innerWidth - w - 18, window.innerHeight - h - 22);
  posX.value = p.x;
  posY.value = p.y;
}

function onHandleResize() {
  const p = clampPanelPos(posX.value, posY.value);
  posX.value = p.x;
  posY.value = p.y;
}

onMounted(() => {
  initPosition();
  window.addEventListener('resize', onHandleResize);
});

onBeforeUnmount(() => {
  window.removeEventListener('resize', onHandleResize);
  cleanupDragMouse?.();
  cleanupWheelMouse?.();
  if (leftPressed.value) emit('mouse-btn', { button: 0, down: false });
  if (rightPressed.value) emit('mouse-btn', { button: 2, down: false });
  if (middlePressed.value) emit('mouse-btn', { button: 1, down: false });
});

// --- Panel dragging (Touch + Mouse) ---
function onDragStartTouch(e: TouchEvent) {
  if (e.changedTouches.length === 0) return;
  const t = e.changedTouches[0];
  draggingPanel = true;
  panelTouchId = t.identifier;
  panelStartX = t.clientX;
  panelStartY = t.clientY;
  panelOriginX = posX.value;
  panelOriginY = posY.value;
}

function onDragMoveTouch(e: TouchEvent) {
  if (!draggingPanel || panelTouchId === null) return;
  for (const t of Array.from(e.changedTouches)) {
    if (t.identifier !== panelTouchId) continue;
    const p = clampPanelPos(panelOriginX + (t.clientX - panelStartX), panelOriginY + (t.clientY - panelStartY));
    posX.value = p.x;
    posY.value = p.y;
  }
}

function onDragEndTouch(e: TouchEvent) {
  if (panelTouchId === null) return;
  for (const t of Array.from(e.changedTouches)) {
    if (t.identifier === panelTouchId) {
      draggingPanel = false;
      panelTouchId = null;
      return;
    }
  }
}

function onDragStartMouse(e: MouseEvent) {
  cleanupDragMouse?.();
  draggingPanel = true;
  panelStartX = e.clientX;
  panelStartY = e.clientY;
  panelOriginX = posX.value;
  panelOriginY = posY.value;
  const onMove = (me: MouseEvent) => {
    if (!draggingPanel) return;
    const p = clampPanelPos(panelOriginX + (me.clientX - panelStartX), panelOriginY + (me.clientY - panelStartY));
    posX.value = p.x;
    posY.value = p.y;
  };
  const cleanup = () => {
    draggingPanel = false;
    window.removeEventListener('mousemove', onMove);
    window.removeEventListener('mouseup', onUp);
    if (cleanupDragMouse === cleanup) cleanupDragMouse = null;
  };
  const onUp = () => {
    cleanup();
  };
  cleanupDragMouse = cleanup;
  window.addEventListener('mousemove', onMove);
  window.addEventListener('mouseup', onUp);
}

// --- Mouse buttons ---
function onLeftDown() {
  if (leftPressed.value) return;
  leftPressed.value = true;
  emit('mouse-btn', { button: 0, down: true });
}
function onLeftUp() {
  if (!leftPressed.value) return;
  leftPressed.value = false;
  emit('mouse-btn', { button: 0, down: false });
}

function onRightDown() {
  if (rightPressed.value) return;
  rightPressed.value = true;
  emit('mouse-btn', { button: 2, down: true });
}
function onRightUp() {
  if (!rightPressed.value) return;
  rightPressed.value = false;
  emit('mouse-btn', { button: 2, down: false });
}

// --- Middle wheel capsule ---
function onWheelStart(e: TouchEvent) {
  if (e.changedTouches.length === 0) return;
  const t = e.changedTouches[0];
  wheelTouchId = t.identifier;
  wheelStartY = t.clientY;
  wheelLastY = t.clientY;
  wheelAccum = 0;
  wheelMoved = false;
  middlePressed.value = true;
}

function onWheelMove(e: TouchEvent) {
  if (wheelTouchId === null) return;
  for (const t of Array.from(e.changedTouches)) {
    if (t.identifier !== wheelTouchId) continue;
    const dy = t.clientY - wheelLastY;
    wheelLastY = t.clientY;
    if (Math.abs(t.clientY - wheelStartY) > 6) {
      wheelMoved = true;
    }
    wheelAccum += dy;
    if (Math.abs(wheelAccum) >= 10) {
      const steps = Math.trunc(wheelAccum / 10);
      wheelAccum -= steps * 10;
      emit('wheel', { dx: 0, dy: -steps * 60 });
    }
  }
}

function onWheelEnd(e: TouchEvent) {
  if (wheelTouchId === null) return;
  let matched = false;
  for (const t of Array.from(e.changedTouches)) {
    if (t.identifier === wheelTouchId) {
      matched = true;
      break;
    }
  }
  if (!matched) return;
  if (!wheelMoved) {
    emit('mouse-btn', { button: 1, down: true });
    setTimeout(() => {
      middlePressed.value = false;
      emit('mouse-btn', { button: 1, down: false });
    }, 45);
  } else {
    middlePressed.value = false;
  }
  wheelTouchId = null;
}

function onWheelMouseDown(e: MouseEvent) {
  cleanupWheelMouse?.();
  wheelMouseDragging = true;
  wheelStartY = e.clientY;
  wheelLastY = e.clientY;
  wheelAccum = 0;
  wheelMoved = false;
  middlePressed.value = true;
  const onMove = (me: MouseEvent) => {
    if (!wheelMouseDragging) return;
    const dy = me.clientY - wheelLastY;
    wheelLastY = me.clientY;
    if (Math.abs(me.clientY - wheelStartY) > 6) {
      wheelMoved = true;
    }
    wheelAccum += dy;
    if (Math.abs(wheelAccum) >= 10) {
      const steps = Math.trunc(wheelAccum / 10);
      wheelAccum -= steps * 10;
      emit('wheel', { dx: 0, dy: -steps * 60 });
    }
  };
  const cleanup = () => {
    wheelMouseDragging = false;
    window.removeEventListener('mousemove', onMove);
    window.removeEventListener('mouseup', onUp);
    if (cleanupWheelMouse === cleanup) cleanupWheelMouse = null;
  };
  const onUp = () => {
    cleanup();
    if (!wheelMoved) {
      emit('mouse-btn', { button: 1, down: true });
      setTimeout(() => {
        middlePressed.value = false;
        emit('mouse-btn', { button: 1, down: false });
      }, 45);
    } else {
      middlePressed.value = false;
    }
  };
  cleanupWheelMouse = cleanup;
  window.addEventListener('mousemove', onMove);
  window.addEventListener('mouseup', onUp);
}

// --- Touchpad palm surface ---
function onSurfaceStart(e: TouchEvent) {
  const wasEmpty = surfaceTouches.size === 0;
  for (const t of Array.from(e.changedTouches)) {
    surfaceTouches.set(t.identifier, { x: t.clientX, y: t.clientY });
  }
  if (wasEmpty) {
    surfaceStartTs = performance.now();
    surfaceMoved = false;
    surfaceMaxTouches = 0;
  }
  if (e.touches.length > surfaceMaxTouches) {
    surfaceMaxTouches = e.touches.length;
  }
}

function onSurfaceMove(e: TouchEvent) {
  if (e.touches.length === 1) {
    const t = e.touches[0];
    const prev = surfaceTouches.get(t.identifier);
    if (!prev) return;
    const dx = t.clientX - prev.x;
    const dy = t.clientY - prev.y;
    if (Math.abs(dx) > 2 || Math.abs(dy) > 2) surfaceMoved = true;
    surfaceTouches.set(t.identifier, { x: t.clientX, y: t.clientY });
    emit('move-delta', { dx: dx * 1.4, dy: dy * 1.4 });
  }
}

function onSurfaceEnd(e: TouchEvent) {
  for (const t of Array.from(e.changedTouches)) {
    surfaceTouches.delete(t.identifier);
  }
  if (e.touches.length > 0) return;

  const dur = performance.now() - surfaceStartTs;
  const peak = surfaceMaxTouches;
  surfaceMaxTouches = 0;

  if (peak === 2 && !surfaceMoved && dur < 340) {
    emit('right-click');
    return;
  }
  if (peak === 1 && !surfaceMoved && dur < 280) {
    const now = performance.now();
    if (now - lastSurfaceTapTs < 320) {
      lastSurfaceTapTs = 0;
      emit('double-click');
    } else {
      lastSurfaceTapTs = now;
      emit('left-click');
    }
  }
}

function onSurfaceCancel() {
  surfaceTouches.clear();
  surfaceMaxTouches = 0;
}

// --- Deduplicated action triggers ---
function triggerClose(fromTouch: boolean) {
  const now = performance.now();
  if (fromTouch) {
    lastTouchCloseTs = now;
  } else if (now - lastTouchCloseTs < 400) {
    return;
  }
  emit('close');
}

function triggerDoubleClick(fromTouch: boolean) {
  const now = performance.now();
  if (fromTouch) {
    lastTouchDoubleTs = now;
  } else if (now - lastTouchDoubleTs < 400) {
    return;
  }
  emit('double-click');
}

function triggerToggleDragLock(fromTouch: boolean) {
  const now = performance.now();
  if (fromTouch) {
    lastTouchDragLockTs = now;
  } else if (now - lastTouchDragLockTs < 400) {
    return;
  }
  emit('toggle-drag-lock');
}
</script>

<template>
  <div
    ref="padEl"
    class="vmouse-wrap"
    :style="{ left: `${posX}px`, top: `${posY}px` }"
    @touchstart.stop.prevent
    @touchmove.stop.prevent
    @touchend.stop.prevent
    @mousedown.stop
    @click.stop
  >
    <button
      type="button"
      class="vmouse-close"
      title="关闭虚拟鼠标"
      @touchstart.stop
      @touchend.stop.prevent="triggerClose(true)"
      @click.stop="triggerClose(false)"
    >
      <X :size="13" />
    </button>

    <div class="vmouse-body">
      <!-- Top drag grip bar -->
      <div
        class="vmouse-grip"
        title="按住拖动位置"
        @touchstart.stop.prevent="onDragStartTouch"
        @touchmove.stop.prevent="onDragMoveTouch"
        @touchend.stop.prevent="onDragEndTouch"
        @touchcancel.stop.prevent="onDragEndTouch"
        @mousedown.stop.prevent="onDragStartMouse"
      ></div>

      <!-- Upper split buttons + center scroll wheel capsule -->
      <div class="vmouse-top">
        <button
          type="button"
          class="vm-btn left mono"
          :class="{ active: leftPressed || props.dragLocked }"
          @touchstart.stop.prevent="onLeftDown"
          @touchend.stop.prevent="onLeftUp"
          @touchcancel.stop.prevent="onLeftUp"
          @mousedown.stop.prevent="onLeftDown"
          @mouseup.stop.prevent="onLeftUp"
          @mouseleave="onLeftUp"
        >
          <span>L</span>
          <span class="vm-btn-sub">左键</span>
        </button>

        <button
          type="button"
          class="vm-btn right mono"
          :class="{ active: rightPressed }"
          @touchstart.stop.prevent="onRightDown"
          @touchend.stop.prevent="onRightUp"
          @touchcancel.stop.prevent="onRightUp"
          @mousedown.stop.prevent="onRightDown"
          @mouseup.stop.prevent="onRightUp"
          @mouseleave="onRightUp"
        >
          <span>R</span>
          <span class="vm-btn-sub">右键</span>
        </button>

        <div
          class="vm-wheel"
          :class="{ active: middlePressed }"
          @touchstart.stop.prevent="onWheelStart"
          @touchmove.stop.prevent="onWheelMove"
          @touchend.stop.prevent="onWheelEnd"
          @touchcancel.stop.prevent="onWheelEnd"
          @mousedown.stop.prevent="onWheelMouseDown"
        >
          <i></i>
        </div>
      </div>

      <!-- Ergonomic palm touchpad area -->
      <div
        class="vmouse-palm"
        @touchstart.stop.prevent="onSurfaceStart"
        @touchmove.stop.prevent="onSurfaceMove"
        @touchend.stop.prevent="onSurfaceEnd"
        @touchcancel.stop.prevent="onSurfaceCancel"
      >
        <span class="vm-palm-title mono">触控滑板区</span>
        <span class="vm-palm-hint">轻点左 · 双指右 · 拖动移鼠</span>
      </div>

      <!-- Lower capsule actions -->
      <div class="vmouse-foot">
        <button
          type="button"
          class="vm-pill mono"
          @touchend.stop.prevent="triggerDoubleClick(true)"
          @click.stop="triggerDoubleClick(false)"
        >
          2× 双击
        </button>
        <button
          type="button"
          class="vm-pill mono"
          :class="{ active: props.dragLocked }"
          @touchend.stop.prevent="triggerToggleDragLock(true)"
          @click.stop="triggerToggleDragLock(false)"
        >
          <span v-if="props.dragLocked" class="vm-lock-dot"></span>
          <span>{{ props.dragLocked ? '解锁拖拽' : '拖拽锁' }}</span>
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.vmouse-wrap {
  position: fixed;
  z-index: 33;
  width: 158px;
  height: 256px;
  touch-action: none;
  user-select: none;
}

.vmouse-close {
  position: absolute;
  top: -6px;
  right: -6px;
  width: 24px;
  height: 24px;
  border-radius: 50%;
  background: rgba(16, 16, 20, 0.96);
  border: 1px solid rgba(255, 255, 255, 0.42);
  color: #f4f4f5;
  display: grid;
  place-items: center;
  z-index: 5;
  box-shadow: 0 4px 12px rgba(0, 0, 0, 0.5);
}
.vmouse-close:active {
  background: #f4f4f5;
  color: #09090b;
}

.vmouse-body {
  width: 100%;
  height: 100%;
  display: flex;
  flex-direction: column;
  background: linear-gradient(180deg, rgba(28, 28, 34, 0.94) 0%, rgba(12, 12, 15, 0.95) 62%, rgba(9, 9, 12, 0.96) 100%);
  border: 1.5px solid rgba(255, 255, 255, 0.42);
  border-radius: 79px 79px 70px 70px / 72px 72px 62px 62px;
  color: #f4f4f5;
  box-shadow:
    0 18px 40px rgba(0, 0, 0, 0.65),
    inset 0 1px 0 rgba(255, 255, 255, 0.22),
    inset 0 -10px 24px rgba(0, 0, 0, 0.45);
  overflow: hidden;
  position: relative;
}

.vmouse-grip {
  position: absolute;
  top: 5px;
  left: 50%;
  transform: translateX(-50%);
  width: 36px;
  height: 5px;
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.32);
  cursor: move;
  z-index: 4;
  touch-action: none;
}
/* Larger invisible touch hit target for easier dragging */
.vmouse-grip::after {
  content: '';
  position: absolute;
  inset: -8px -18px;
}

.vmouse-top {
  position: relative;
  height: 92px;
  display: grid;
  grid-template-columns: 1fr 1fr;
  border-bottom: 1px solid rgba(255, 255, 255, 0.18);
  flex-shrink: 0;
}

.vm-btn {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding-top: 14px;
  font-size: 13px;
  font-weight: 800;
  color: #f4f4f5;
  background: rgba(255, 255, 255, 0.02);
  border: none;
  touch-action: none;
  transition: background 0.1s, color 0.1s;
}
.vm-btn.left {
  border-right: 1px solid rgba(255, 255, 255, 0.14);
  padding-right: 16px;
}
.vm-btn.right {
  padding-left: 16px;
}
.vm-btn-sub {
  font-size: 9px;
  font-weight: 500;
  opacity: 0.55;
  margin-top: 1px;
}
.vm-btn.active {
  background: #f4f4f5;
  color: #09090b;
}

.vm-wheel {
  position: absolute;
  top: 18px;
  left: 50%;
  transform: translateX(-50%);
  width: 24px;
  height: 60px;
  border-radius: 99px;
  background: linear-gradient(180deg, #1b1b20 0%, #2c2c34 50%, #151519 100%);
  border: 1.5px solid rgba(255, 255, 255, 0.52);
  box-shadow: 0 3px 10px rgba(0, 0, 0, 0.65);
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 4px;
  cursor: ns-resize;
  touch-action: none;
  z-index: 3;
}
.vm-wheel::before,
.vm-wheel::after {
  content: '';
  width: 10px;
  height: 1.5px;
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.52);
}
.vm-wheel i {
  display: block;
  width: 12px;
  height: 2px;
  border-radius: 99px;
  background: rgba(255, 255, 255, 0.78);
}
.vm-wheel.active {
  background: #f4f4f5;
  border-color: #ffffff;
}
.vm-wheel.active i,
.vm-wheel.active::before,
.vm-wheel.active::after {
  background: #09090b;
}

.vmouse-palm {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 3px;
  background-image: radial-gradient(rgba(255, 255, 255, 0.11) 1px, transparent 1px);
  background-size: 13px 13px;
  padding: 6px 14px;
  text-align: center;
  touch-action: none;
}
.vm-palm-title {
  font-size: 10.5px;
  color: rgba(244, 244, 245, 0.78);
  letter-spacing: 0.06em;
  pointer-events: none;
}
.vm-palm-hint {
  font-size: 9px;
  color: rgba(244, 244, 245, 0.44);
  pointer-events: none;
}

.vmouse-foot {
  padding: 8px 18px 14px;
  display: flex;
  gap: 6px;
  justify-content: center;
  flex-shrink: 0;
}

.vm-pill {
  flex: 1;
  height: 28px;
  border-radius: 99px;
  border: 1px solid rgba(255, 255, 255, 0.28);
  background: rgba(255, 255, 255, 0.06);
  color: #e4e4e7;
  font-size: 10px;
  font-weight: 700;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  white-space: nowrap;
}
.vm-pill.active {
  background: #f4f4f5;
  color: #09090b;
  border-color: #f4f4f5;
}
.vm-lock-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: #09090b;
  flex-shrink: 0;
}
</style>
