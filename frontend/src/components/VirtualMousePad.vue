<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount } from 'vue';
import { X, GripHorizontal } from 'lucide-vue-next';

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

function clampPanelPos(x: number, y: number) {
  const el = padEl.value;
  const w = el?.offsetWidth || 168;
  const h = el?.offsetHeight || 226;
  const maxX = Math.max(8, window.innerWidth - w - 8);
  const maxY = Math.max(8, window.innerHeight - h - 8);
  return {
    x: Math.max(8, Math.min(maxX, x)),
    y: Math.max(8, Math.min(maxY, y)),
  };
}

function initPosition() {
  const el = padEl.value;
  const w = el?.offsetWidth || 168;
  const h = el?.offsetHeight || 226;
  const p = clampPanelPos(window.innerWidth - w - 16, window.innerHeight - h - 22);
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

function onDragEndTouch() {
  draggingPanel = false;
  panelTouchId = null;
}

function onDragStartMouse(e: MouseEvent) {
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
  const onUp = () => {
    draggingPanel = false;
    window.removeEventListener('mousemove', onMove);
    window.removeEventListener('mouseup', onUp);
  };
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

// --- Middle wheel strip ---
function onWheelStart(e: TouchEvent) {
  if (e.changedTouches.length === 0) return;
  const t = e.changedTouches[0];
  wheelTouchId = t.identifier;
  wheelStartY = t.clientY;
  wheelLastY = t.clientY;
  wheelAccum = 0;
  wheelMoved = false;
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
      // Slide down -> scroll down (negative Windows delta)
      emit('wheel', { dx: 0, dy: -steps * 60 });
    }
  }
}

function onWheelEnd() {
  if (!wheelMoved && wheelTouchId !== null) {
    middlePressed.value = true;
    emit('mouse-btn', { button: 1, down: true });
    setTimeout(() => {
      middlePressed.value = false;
      emit('mouse-btn', { button: 1, down: false });
    }, 45);
  }
  wheelTouchId = null;
}

// --- Touchpad body surface ---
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
</script>

<template>
  <div
    ref="padEl"
    class="vmouse-panel"
    :style="{ left: `${posX}px`, top: `${posY}px` }"
    @touchstart.stop.prevent
    @touchmove.stop.prevent
    @touchend.stop.prevent
    @mousedown.stop
    @click.stop
  >
    <div
      class="vmouse-head mono"
      @touchstart.stop.prevent="onDragStartTouch"
      @touchmove.stop.prevent="onDragMoveTouch"
      @touchend.stop.prevent="onDragEndTouch"
      @touchcancel.stop.prevent="onDragEndTouch"
      @mousedown.stop.prevent="onDragStartMouse"
    >
      <GripHorizontal :size="13" />
      <span>虚拟鼠标</span>
      <button
        type="button"
        class="vmouse-close"
        @touchstart.stop
        @touchend.stop.prevent="emit('close')"
        @click.stop="emit('close')"
      >
        <X :size="13" />
      </button>
    </div>

    <div class="vmouse-buttons">
      <button
        type="button"
        class="vm-btn mono"
        :class="{ active: leftPressed || props.dragLocked }"
        @touchstart.stop.prevent="onLeftDown"
        @touchend.stop.prevent="onLeftUp"
        @touchcancel.stop.prevent="onLeftUp"
        @mousedown.stop.prevent="onLeftDown"
        @mouseup.stop.prevent="onLeftUp"
        @mouseleave="onLeftUp"
      >
        L
      </button>
      <div
        class="vm-wheel mono"
        :class="{ active: middlePressed }"
        @touchstart.stop.prevent="onWheelStart"
        @touchmove.stop.prevent="onWheelMove"
        @touchend.stop.prevent="onWheelEnd"
        @touchcancel.stop.prevent="onWheelEnd"
      >
        ⇅
      </div>
      <button
        type="button"
        class="vm-btn mono"
        :class="{ active: rightPressed }"
        @touchstart.stop.prevent="onRightDown"
        @touchend.stop.prevent="onRightUp"
        @touchcancel.stop.prevent="onRightUp"
        @mousedown.stop.prevent="onRightDown"
        @mouseup.stop.prevent="onRightUp"
        @mouseleave="onRightUp"
      >
        R
      </button>
    </div>

    <div
      class="vmouse-surface"
      @touchstart.stop.prevent="onSurfaceStart"
      @touchmove.stop.prevent="onSurfaceMove"
      @touchend.stop.prevent="onSurfaceEnd"
      @touchcancel.stop.prevent="onSurfaceCancel"
    >
      <span class="mono">滑板区</span>
      <span class="vm-hint">轻点左 · 双指右</span>
    </div>

    <div class="vmouse-actions">
      <button
        type="button"
        class="vm-act mono"
        @touchend.stop.prevent="emit('double-click')"
        @click.stop="emit('double-click')"
      >
        2×L 双击
      </button>
      <button
        type="button"
        class="vm-act mono"
        :class="{ active: props.dragLocked }"
        @touchend.stop.prevent="emit('toggle-drag-lock')"
        @click.stop="emit('toggle-drag-lock')"
      >
        {{ props.dragLocked ? '解锁拖拽' : '拖拽锁' }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.vmouse-panel {
  position: fixed;
  z-index: 33;
  width: 168px;
  background: rgba(12, 12, 15, 0.84);
  backdrop-filter: blur(8px);
  border: 1px solid rgba(255, 255, 255, 0.34);
  border-radius: 4px;
  color: #f4f4f5;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.55);
  overflow: hidden;
  touch-action: none;
  user-select: none;
}

.vmouse-head {
  display: flex;
  align-items: center;
  gap: 5px;
  padding: 6px 8px;
  background: rgba(255, 255, 255, 0.08);
  border-bottom: 1px solid rgba(255, 255, 255, 0.16);
  font-size: 11px;
  font-weight: 700;
  cursor: move;
}

.vmouse-head span {
  flex: 1;
}

.vmouse-close {
  width: 22px;
  height: 22px;
  display: grid;
  place-items: center;
  border-radius: 2px;
  color: #d4d4d8;
}
.vmouse-close:active {
  background: rgba(255, 255, 255, 0.18);
}

.vmouse-buttons {
  display: grid;
  grid-template-columns: 1fr 38px 1fr;
  height: 46px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.16);
}

.vm-btn,
.vm-wheel {
  display: grid;
  place-items: center;
  font-size: 13px;
  font-weight: 800;
  color: #f4f4f5;
  touch-action: none;
}

.vm-btn {
  border: none;
  background: rgba(255, 255, 255, 0.03);
}

.vm-wheel {
  border-left: 1px solid rgba(255, 255, 255, 0.16);
  border-right: 1px solid rgba(255, 255, 255, 0.16);
  background: rgba(255, 255, 255, 0.06);
  font-size: 14px;
}

.vm-btn.active,
.vm-wheel.active {
  background: #f4f4f5;
  color: #09090b;
}

.vmouse-surface {
  height: 92px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 4px;
  background-image:
    radial-gradient(rgba(255, 255, 255, 0.12) 1px, transparent 1px);
  background-size: 14px 14px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.16);
  touch-action: none;
}

.vmouse-surface span {
  font-size: 11px;
  color: rgba(244, 244, 245, 0.72);
  pointer-events: none;
}

.vmouse-surface .vm-hint {
  font-size: 9.5px;
  color: rgba(244, 244, 245, 0.45);
}

.vmouse-actions {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 1px;
  background: rgba(255, 255, 255, 0.14);
}

.vm-act {
  height: 32px;
  font-size: 10.5px;
  font-weight: 700;
  background: rgba(16, 16, 20, 0.9);
  color: #e4e4e7;
}

.vm-act.active {
  background: #f4f4f5;
  color: #09090b;
}
</style>
