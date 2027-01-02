<script setup lang="ts">
import { ref, computed, watch, nextTick, onMounted, onBeforeUnmount } from 'vue';
import { ChevronDown, Hand, MousePointer2, RotateCcw, Settings2, X, ZoomIn, ZoomOut } from 'lucide-vue-next';
import { hideAndroidSoftKeyboard } from '@/bridge/native';
import {
  state,
  persistPrefs,
  DEFAULT_PHONE_KB_SHORTCUTS,
  DEFAULT_PC_KB_SHORTCUTS,
  type KbShortcutItem,
} from '@/stores/app';
import { COMBO_KEY_GROUPS, formatComboLabel, keyCodeToLabel } from '@/core/keys';

type KeyboardMode = 'phone' | 'pc';
type PcPage = 'main' | 'fn';
type ModCode = 'ControlLeft' | 'AltLeft' | 'ShiftLeft' | 'MetaLeft';
type ModState = 'off' | 'armed' | 'locked';

interface KeyDef {
  code: string;
  label: string;
  shiftLabel?: string;
  flex?: number;
  mod?: ModCode;
  repeat?: boolean;
}

const props = defineProps<{
  panMode: boolean;
  zoom: number;
  initialMode?: KeyboardMode;
  imeOffsetPx?: number;
}>();

const emit = defineEmits<{
  (e: 'close'): void;
  (e: 'mode-change', mode: KeyboardMode): void;
  (e: 'key', payload: { code: string; down: boolean }): void;
  (e: 'combo', combo: string): void;
  (e: 'type-text', text: string): void;
  (e: 'toggle-pan'): void;
  (e: 'zoom-step', factor: number): void;
  (e: 'reset-viewport'): void;
}>();

const mode = ref<KeyboardMode>(props.initialMode || 'phone');
const pcPage = ref<PcPage>('main');
const phoneText = ref('');
const phoneInputEl = ref<HTMLInputElement | null>(null);
const panelEl = ref<HTMLElement | null>(null);

// Sticky modifiers for PC simulated keyboard
const modStates = ref<Record<ModCode, ModState>>({
  ControlLeft: 'off',
  AltLeft: 'off',
  ShiftLeft: 'off',
  MetaLeft: 'off',
});

const MOD_LABELS: Record<ModCode, string> = {
  ControlLeft: 'Ctrl',
  AltLeft: 'Alt',
  ShiftLeft: 'Shift',
  MetaLeft: 'Win',
};

const activeModList = computed(() => {
  return (Object.keys(modStates.value) as ModCode[]).filter((m) => modStates.value[m] !== 'off');
});

const shiftActive = computed(() => modStates.value.ShiftLeft !== 'off');

const phoneShortcuts = computed<KbShortcutItem[]>(() =>
  Array.isArray(state.prefs.phoneKbShortcuts) ? state.prefs.phoneKbShortcuts : DEFAULT_PHONE_KB_SHORTCUTS,
);
const pcCombos = computed<KbShortcutItem[]>(() =>
  Array.isArray(state.prefs.pcKbShortcuts) ? state.prefs.pcKbShortcuts : DEFAULT_PC_KB_SHORTCUTS,
);

// Customizable shortcut editor state
const scEditorOpen = ref(false);
const scNewKeys = ref<string[]>([]);
const scCustomLabel = ref('');
const scPreviewLabel = computed(() => scCustomLabel.value.trim() || formatComboLabel(scNewKeys.value));
const activeShortcutList = computed<KbShortcutItem[]>(() =>
  mode.value === 'phone' ? phoneShortcuts.value : pcCombos.value,
);

function openShortcutEditor() {
  scNewKeys.value = [];
  scCustomLabel.value = '';
  scEditorOpen.value = true;
}

function toggleScKey(code: string) {
  if (scNewKeys.value.includes(code)) {
    scNewKeys.value = scNewKeys.value.filter((c) => c !== code);
  } else if (scNewKeys.value.length < 6) {
    scNewKeys.value = [...scNewKeys.value, code];
  }
}

function saveShortcutList(next: KbShortcutItem[]) {
  if (mode.value === 'phone') {
    state.prefs.phoneKbShortcuts = next;
  } else {
    state.prefs.pcKbShortcuts = next;
  }
  persistPrefs();
}

function addCustomShortcut() {
  if (scNewKeys.value.length === 0) return;
  const item: KbShortcutItem = {
    label: scPreviewLabel.value.slice(0, 14),
    combo: scNewKeys.value.join('+'),
  };
  saveShortcutList([...activeShortcutList.value, item]);
  scNewKeys.value = [];
  scCustomLabel.value = '';
}

function moveShortcut(idx: number, dir: -1 | 1) {
  const arr = [...activeShortcutList.value];
  const ni = idx + dir;
  if (ni < 0 || ni >= arr.length) return;
  [arr[idx], arr[ni]] = [arr[ni], arr[idx]];
  saveShortcutList(arr);
}

function removeShortcut(idx: number) {
  const arr = [...activeShortcutList.value];
  arr.splice(idx, 1);
  saveShortcutList(arr);
}

function resetShortcuts() {
  saveShortcutList(
    (mode.value === 'phone' ? DEFAULT_PHONE_KB_SHORTCUTS : DEFAULT_PC_KB_SHORTCUTS).map((x) => ({ ...x })),
  );
}

const MAIN_ROWS: KeyDef[][] = [
  [
    { code: 'Escape', label: 'Esc', flex: 1.1 },
    { code: 'Backquote', label: '`', shiftLabel: '~' },
    { code: 'Digit1', label: '1', shiftLabel: '!' },
    { code: 'Digit2', label: '2', shiftLabel: '@' },
    { code: 'Digit3', label: '3', shiftLabel: '#' },
    { code: 'Digit4', label: '4', shiftLabel: '$' },
    { code: 'Digit5', label: '5', shiftLabel: '%' },
    { code: 'Digit6', label: '6', shiftLabel: '^' },
    { code: 'Digit7', label: '7', shiftLabel: '&' },
    { code: 'Digit8', label: '8', shiftLabel: '*' },
    { code: 'Digit9', label: '9', shiftLabel: '(' },
    { code: 'Digit0', label: '0', shiftLabel: ')' },
    { code: 'Minus', label: '-', shiftLabel: '_' },
    { code: 'Equal', label: '=', shiftLabel: '+' },
    { code: 'Backspace', label: '⌫', flex: 1.5, repeat: true },
  ],
  [
    { code: 'Tab', label: 'Tab', flex: 1.35 },
    { code: 'KeyQ', label: 'q', shiftLabel: 'Q' },
    { code: 'KeyW', label: 'w', shiftLabel: 'W' },
    { code: 'KeyE', label: 'e', shiftLabel: 'E' },
    { code: 'KeyR', label: 'r', shiftLabel: 'R' },
    { code: 'KeyT', label: 't', shiftLabel: 'T' },
    { code: 'KeyY', label: 'y', shiftLabel: 'Y' },
    { code: 'KeyU', label: 'u', shiftLabel: 'U' },
    { code: 'KeyI', label: 'i', shiftLabel: 'I' },
    { code: 'KeyO', label: 'o', shiftLabel: 'O' },
    { code: 'KeyP', label: 'p', shiftLabel: 'P' },
    { code: 'BracketLeft', label: '[', shiftLabel: '{' },
    { code: 'BracketRight', label: ']', shiftLabel: '}' },
    { code: 'Backslash', label: '\\', shiftLabel: '|', flex: 1.15 },
  ],
  [
    { code: 'CapsLock', label: 'Caps', flex: 1.5 },
    { code: 'KeyA', label: 'a', shiftLabel: 'A' },
    { code: 'KeyS', label: 's', shiftLabel: 'S' },
    { code: 'KeyD', label: 'd', shiftLabel: 'D' },
    { code: 'KeyF', label: 'f', shiftLabel: 'F' },
    { code: 'KeyG', label: 'g', shiftLabel: 'G' },
    { code: 'KeyH', label: 'h', shiftLabel: 'H' },
    { code: 'KeyJ', label: 'j', shiftLabel: 'J' },
    { code: 'KeyK', label: 'k', shiftLabel: 'K' },
    { code: 'KeyL', label: 'l', shiftLabel: 'L' },
    { code: 'Semicolon', label: ';', shiftLabel: ':' },
    { code: 'Quote', label: "'", shiftLabel: '"' },
    { code: 'Enter', label: 'Enter', flex: 1.75 },
  ],
  [
    { code: 'ShiftLeft', label: 'Shift', flex: 1.85, mod: 'ShiftLeft' },
    { code: 'KeyZ', label: 'z', shiftLabel: 'Z' },
    { code: 'KeyX', label: 'x', shiftLabel: 'X' },
    { code: 'KeyC', label: 'c', shiftLabel: 'C' },
    { code: 'KeyV', label: 'v', shiftLabel: 'V' },
    { code: 'KeyB', label: 'b', shiftLabel: 'B' },
    { code: 'KeyN', label: 'n', shiftLabel: 'N' },
    { code: 'KeyM', label: 'm', shiftLabel: 'M' },
    { code: 'Comma', label: ',', shiftLabel: '<' },
    { code: 'Period', label: '.', shiftLabel: '>' },
    { code: 'Slash', label: '/', shiftLabel: '?' },
    { code: 'ArrowUp', label: '↑', repeat: true },
    { code: 'Delete', label: 'Del', flex: 1.15, repeat: true },
  ],
  [
    { code: 'ControlLeft', label: 'Ctrl', flex: 1.3, mod: 'ControlLeft' },
    { code: 'MetaLeft', label: 'Win', flex: 1.15, mod: 'MetaLeft' },
    { code: 'AltLeft', label: 'Alt', flex: 1.15, mod: 'AltLeft' },
    { code: 'Space', label: 'Space', flex: 4.5, repeat: true },
    { code: 'ArrowLeft', label: '←', repeat: true },
    { code: 'ArrowDown', label: '↓', repeat: true },
    { code: 'ArrowRight', label: '→', repeat: true },
    { code: 'ContextMenu', label: 'Menu', flex: 1.15 },
  ],
];

const FN_ROWS: KeyDef[][] = [
  [
    { code: 'F1', label: 'F1' }, { code: 'F2', label: 'F2' }, { code: 'F3', label: 'F3' }, { code: 'F4', label: 'F4' },
    { code: 'F5', label: 'F5' }, { code: 'F6', label: 'F6' }, { code: 'F7', label: 'F7' }, { code: 'F8', label: 'F8' },
    { code: 'F9', label: 'F9' }, { code: 'F10', label: 'F10' }, { code: 'F11', label: 'F11' }, { code: 'F12', label: 'F12' },
  ],
  [
    { code: 'PrintScreen', label: 'PrtSc' },
    { code: 'ScrollLock', label: 'ScrLk' },
    { code: 'Pause', label: 'Pause' },
    { code: 'Insert', label: 'Ins' },
    { code: 'Delete', label: 'Del', repeat: true },
    { code: 'Home', label: 'Home' },
    { code: 'End', label: 'End' },
    { code: 'PageUp', label: 'PgUp' },
    { code: 'PageDown', label: 'PgDn' },
    { code: 'NumLock', label: 'Num' },
  ],
  [
    { code: 'ControlLeft', label: 'Ctrl', mod: 'ControlLeft' },
    { code: 'AltLeft', label: 'Alt', mod: 'AltLeft' },
    { code: 'ShiftLeft', label: 'Shift', mod: 'ShiftLeft' },
    { code: 'MetaLeft', label: 'Win', mod: 'MetaLeft' },
    { code: 'Numpad7', label: '7' },
    { code: 'Numpad8', label: '8' },
    { code: 'Numpad9', label: '9' },
    { code: 'NumpadDivide', label: '/' },
    { code: 'NumpadMultiply', label: '*' },
    { code: 'Backspace', label: '⌫', repeat: true },
  ],
  [
    { code: 'ArrowUp', label: '↑', repeat: true },
    { code: 'Escape', label: 'Esc' },
    { code: 'Tab', label: 'Tab' },
    { code: 'Space', label: 'Space', repeat: true },
    { code: 'Numpad4', label: '4' },
    { code: 'Numpad5', label: '5' },
    { code: 'Numpad6', label: '6' },
    { code: 'NumpadSubtract', label: '-' },
    { code: 'NumpadAdd', label: '+' },
    { code: 'Enter', label: 'Enter' },
  ],
  [
    { code: 'ArrowLeft', label: '←', repeat: true },
    { code: 'ArrowDown', label: '↓', repeat: true },
    { code: 'ArrowRight', label: '→', repeat: true },
    { code: 'Numpad0', label: '0', flex: 2 },
    { code: 'Numpad1', label: '1' },
    { code: 'Numpad2', label: '2' },
    { code: 'Numpad3', label: '3' },
    { code: 'NumpadDecimal', label: '.' },
    { code: 'NumpadEnter', label: '↵' },
  ],
];

const currentRows = computed(() => (pcPage.value === 'main' ? MAIN_ROWS : FN_ROWS));

// Key press visual & repeat / long-press tracking
const activeKeyCode = ref('');
let modHoldTimer: ReturnType<typeof setTimeout> | null = null;
let modLongPressed = false;
let repeatDelayTimer: ReturnType<typeof setTimeout> | null = null;
let repeatIntervalTimer: ReturnType<typeof setInterval> | null = null;

function clearKeyTimers() {
  if (modHoldTimer) {
    clearTimeout(modHoldTimer);
    modHoldTimer = null;
  }
  if (repeatDelayTimer) {
    clearTimeout(repeatDelayTimer);
    repeatDelayTimer = null;
  }
  if (repeatIntervalTimer) {
    clearInterval(repeatIntervalTimer);
    repeatIntervalTimer = null;
  }
}

function releaseAllMods() {
  (Object.keys(modStates.value) as ModCode[]).forEach((code) => {
    if (modStates.value[code] !== 'off') {
      modStates.value[code] = 'off';
      emit('key', { code, down: false });
    }
  });
}

function releaseArmedMods() {
  (Object.keys(modStates.value) as ModCode[]).forEach((code) => {
    if (modStates.value[code] === 'armed') {
      modStates.value[code] = 'off';
      emit('key', { code, down: false });
    }
  });
}

function tapKey(code: string) {
  emit('key', { code, down: true });
  setTimeout(() => emit('key', { code, down: false }), 25);
}

function onKeyDown(k: KeyDef) {
  clearKeyTimers();
  activeKeyCode.value = k.code;

  if (k.mod) {
    const modCode = k.mod;
    modLongPressed = false;
    modHoldTimer = setTimeout(() => {
      modLongPressed = true;
      if (modStates.value[modCode] === 'off') {
        emit('key', { code: modCode, down: true });
      }
      modStates.value[modCode] = 'locked';
    }, 400);
    return;
  }

  emit('key', { code: k.code, down: true });

  if (k.repeat) {
    repeatDelayTimer = setTimeout(() => {
      repeatIntervalTimer = setInterval(() => {
        emit('key', { code: k.code, down: false });
        emit('key', { code: k.code, down: true });
      }, 65);
    }, 360);
  }
}

function onKeyUp(k: KeyDef) {
  clearKeyTimers();
  if (activeKeyCode.value === k.code) {
    activeKeyCode.value = '';
  }

  if (k.mod) {
    const modCode = k.mod;
    if (modLongPressed) {
      modLongPressed = false;
      return;
    }
    const cur = modStates.value[modCode];
    if (cur === 'off') {
      modStates.value[modCode] = 'armed';
      emit('key', { code: modCode, down: true });
    } else {
      modStates.value[modCode] = 'off';
      emit('key', { code: modCode, down: false });
    }
    return;
  }

  emit('key', { code: k.code, down: false });
  // Release one-shot armed modifiers after pressing a normal key
  setTimeout(() => releaseArmedMods(), 20);
}

function onKeyCancel(k: KeyDef) {
  clearKeyTimers();
  if (activeKeyCode.value === k.code) {
    activeKeyCode.value = '';
  }
  if (!k.mod) {
    emit('key', { code: k.code, down: false });
  }
}

function switchMode(next: KeyboardMode) {
  if (mode.value === next) {
    if (next === 'phone') {
      nextTick(() => phoneInputEl.value?.focus());
    }
    return;
  }
  if (mode.value === 'pc') {
    releaseAllMods();
  }
  mode.value = next;
  emit('mode-change', next);
  if (next === 'phone') {
    nextTick(() => phoneInputEl.value?.focus());
  } else {
    phoneInputEl.value?.blur();
    hideAndroidSoftKeyboard();
  }
}

function sendPhoneText() {
  if (!phoneText.value) return;
  emit('type-text', phoneText.value);
  phoneText.value = '';
}

function onPhoneKeydown(ev: KeyboardEvent) {
  if (ev.isComposing) return;
  if (ev.key === 'Enter') {
    ev.preventDefault();
    if (phoneText.value) {
      sendPhoneText();
    } else {
      tapKey('Enter');
    }
  } else if (ev.key === 'Backspace' && !phoneText.value) {
    ev.preventDefault();
    tapKey('Backspace');
  }
}

function onClose() {
  releaseAllMods();
  phoneInputEl.value?.blur();
  hideAndroidSoftKeyboard();
  emit('close');
}

function focusPhoneIfNeeded() {
  if (mode.value === 'phone') {
    nextTick(() => phoneInputEl.value?.focus());
  }
}

function getPanelHeight(): number {
  return panelEl.value?.offsetHeight || (mode.value === 'phone' ? 116 : 265);
}

defineExpose({ getPanelHeight, focusPhoneIfNeeded, releaseAllMods });

watch(
  () => mode.value,
  () => {
    nextTick(() => emit('mode-change', mode.value));
  },
);

onMounted(() => {
  if (mode.value === 'phone') {
    nextTick(() => phoneInputEl.value?.focus());
  }
});

onBeforeUnmount(() => {
  clearKeyTimers();
  releaseAllMods();
  hideAndroidSoftKeyboard();
});
</script>

<template>
  <div
    ref="panelEl"
    class="kb-panel"
    :class="{ 'is-pc': mode === 'pc' }"
    :style="props.imeOffsetPx ? { bottom: `${props.imeOffsetPx}px` } : undefined"
    @touchstart.stop
    @touchmove.stop
    @touchend.stop
    @mousedown.stop
    @click.stop
  >
    <!-- Top control bar -->
    <div class="kb-bar">
      <div class="kb-mode-tabs">
        <button
          type="button"
          class="kb-tab mono"
          :class="{ active: mode === 'phone' }"
          @touchstart.stop
          @mousedown.prevent
          @click="switchMode('phone')"
        >
          手机键盘
        </button>
        <button
          type="button"
          class="kb-tab mono"
          :class="{ active: mode === 'pc' }"
          @touchstart.stop
          @mousedown.prevent
          @click="switchMode('pc')"
        >
          电脑键盘
        </button>
      </div>

      <div class="kb-view-controls">
        <button
          type="button"
          class="kb-ctrl-btn mono"
          :class="{ active: props.panMode }"
          @click="emit('toggle-pan')"
        >
          <Hand v-if="props.panMode" :size="12" />
          <MousePointer2 v-else :size="12" />
          <span>{{ props.panMode ? '移画面' : '移鼠标' }}</span>
        </button>
        <button type="button" class="kb-ctrl-btn icon" title="缩小" @click="emit('zoom-step', 0.8)">
          <ZoomOut :size="12" />
        </button>
        <span class="kb-zoom mono">{{ props.zoom.toFixed(1) }}×</span>
        <button type="button" class="kb-ctrl-btn icon" title="放大" @click="emit('zoom-step', 1.25)">
          <ZoomIn :size="12" />
        </button>
        <button type="button" class="kb-ctrl-btn icon" title="复位画面" @click="emit('reset-viewport')">
          <RotateCcw :size="12" />
        </button>
      </div>

      <button type="button" class="kb-close-btn mono" @click="onClose">
        <ChevronDown :size="14" />
        <span>收起</span>
      </button>
    </div>

    <!-- Mode 1: Phone system keyboard -->
    <div v-if="mode === 'phone'" class="kb-phone-body">
      <div class="kb-pc-toolbar">
        <div class="kb-strip flex-1">
          <button
            v-for="(sc, idx) in phoneShortcuts"
            :key="sc.combo + '_' + idx"
            type="button"
            class="kb-chip mono"
            @click="emit('combo', sc.combo)"
          >
            {{ sc.label }}
          </button>
        </div>
        <button type="button" class="kb-page-btn mono" title="自定义快捷按键" @click="openShortcutEditor">
          <Settings2 :size="12" style="vertical-align:-2px;" /> 自定义
        </button>
      </div>
      <div class="kb-phone-row">
        <input
          ref="phoneInputEl"
          v-model="phoneText"
          class="kb-phone-input"
          type="text"
          enterkeyhint="send"
          autocomplete="off"
          placeholder="输入文字发送至电脑（支持中文）..."
          @keydown="onPhoneKeydown"
        />
        <button type="button" class="kb-action primary" @click="sendPhoneText">发送</button>
        <button type="button" class="kb-action mono" @click="tapKey('Backspace')">⌫</button>
        <button type="button" class="kb-action mono" @click="tapKey('Enter')">↵</button>
      </div>
    </div>

    <!-- Mode 2: Simulated PC keyboard -->
    <div v-else class="kb-pc-body">
      <div class="kb-pc-toolbar">
        <div class="kb-strip flex-1">
          <template v-if="activeModList.length > 0">
            <span
              v-for="m in activeModList"
              :key="m"
              class="kb-mod-badge mono"
              :class="{ locked: modStates[m] === 'locked' }"
            >
              {{ MOD_LABELS[m] }}{{ modStates[m] === 'locked' ? '🔒' : '+' }}
            </span>
            <button type="button" class="kb-chip mono danger" @click="releaseAllMods">清空</button>
          </template>
          <button
            v-for="(c, idx) in pcCombos"
            :key="c.combo + '_' + idx"
            type="button"
            class="kb-chip mono"
            @click="emit('combo', c.combo)"
          >
            {{ c.label }}
          </button>
        </div>
        <button type="button" class="kb-page-btn mono" title="自定义快捷按键" @click="openShortcutEditor">
          <Settings2 :size="12" />
        </button>
        <button
          type="button"
          class="kb-page-btn mono"
          :class="{ active: pcPage === 'fn' }"
          @click="pcPage = pcPage === 'main' ? 'fn' : 'main'"
        >
          {{ pcPage === 'main' ? 'Fn / 数字' : '主键盘' }}
        </button>
      </div>

      <div class="kb-rows">
        <div v-for="(row, rIdx) in currentRows" :key="rIdx" class="kb-row">
          <button
            v-for="k in row"
            :key="k.code + '_' + rIdx"
            type="button"
            class="kb-key mono"
            :class="{
              active: activeKeyCode === k.code,
              'mod-armed': k.mod && modStates[k.mod] === 'armed',
              'mod-locked': k.mod && modStates[k.mod] === 'locked',
              'is-mod': Boolean(k.mod),
            }"
            :style="{ flex: k.flex ?? 1 }"
            @touchstart.stop.prevent="onKeyDown(k)"
            @touchend.stop.prevent="onKeyUp(k)"
            @touchcancel.stop.prevent="onKeyCancel(k)"
            @mousedown.stop.prevent="onKeyDown(k)"
            @mouseup.stop.prevent="onKeyUp(k)"
          >
            {{ shiftActive && k.shiftLabel ? k.shiftLabel : k.label }}
          </button>
        </div>
      </div>
    </div>

    <!-- Custom Keyboard Shortcut Bar Editor Modal -->
    <div
      v-if="scEditorOpen"
      class="modal-backdrop"
      style="z-index:80;"
      @touchstart.stop
      @click.self="scEditorOpen = false"
    >
      <div class="modal mech-box kb-sc-modal" @click.stop>
        <div class="modal-head">
          <b class="mono">SHORTCUTS // {{ mode === 'phone' ? '手机键盘上方' : '电脑键盘上方' }}</b>
          <button class="icon-btn" type="button" @click="scEditorOpen = false"><X :size="15" /></button>
        </div>

        <div class="kb-sc-list">
          <div v-for="(it, idx) in activeShortcutList" :key="it.combo + '_' + idx" class="kb-sc-row">
            <div style="min-width:0;flex:1;">
              <b class="mono">{{ it.label }}</b>
              <span class="mono kb-sc-code">{{ it.combo }}</span>
            </div>
            <div style="display:flex;gap:4px;">
              <button class="btn ghost sm" type="button" @click="moveShortcut(idx, -1)">↑</button>
              <button class="btn ghost sm" type="button" @click="moveShortcut(idx, 1)">↓</button>
              <button class="btn ghost sm" type="button" @click="removeShortcut(idx)">删</button>
            </div>
          </div>
          <div v-if="activeShortcutList.length === 0" class="mono" style="font-size:11px;color:var(--ink-3);padding:8px;">
            暂无快捷按键，请在下方点选添加
          </div>
        </div>

        <div class="kb-sc-add">
          <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px;">
            <span style="font-size:11px;font-weight:600;color:var(--ink-2);">添加新按键/自由组合（最多 6 键）</span>
            <button class="btn ghost sm" type="button" @click="scNewKeys = []">清空</button>
          </div>
          <div class="kb-sc-seq">
            <span v-if="scNewKeys.length === 0" style="font-size:11px;color:var(--ink-3);">点击下方任意按键加入组合（支持 A+D 等）</span>
            <span v-for="code in scNewKeys" :key="code" class="kb-sc-pill mono" @click="toggleScKey(code)">
              {{ keyCodeToLabel(code) }} ×
            </span>
          </div>
          <div class="kb-sc-palette">
            <div v-for="grp in COMBO_KEY_GROUPS" :key="grp.title" style="margin-bottom:6px;">
              <div style="font-size:10px;color:var(--ink-3);margin-bottom:3px;">{{ grp.title }}</div>
              <div class="kb-sc-keys">
                <button
                  v-for="[lbl, code] in grp.keys"
                  :key="code"
                  type="button"
                  class="kb-sc-key mono"
                  :class="{ active: scNewKeys.includes(code) }"
                  @click="toggleScKey(code)"
                >
                  {{ lbl }}
                </button>
              </div>
            </div>
          </div>
          <div style="display:flex;gap:6px;margin-top:8px;align-items:center;">
            <input v-model="scCustomLabel" class="input" maxlength="14" placeholder="显示名称（留空自动生成）" style="flex:1;padding:5px 8px;font-size:11.5px;" />
            <button class="btn primary sm" type="button" :disabled="scNewKeys.length === 0" @click="addCustomShortcut">
              + 添加
            </button>
          </div>
        </div>

        <div style="display:flex;justify-content:space-between;margin-top:10px;">
          <button class="btn ghost sm" type="button" @click="resetShortcuts">恢复默认</button>
          <button class="btn primary sm" type="button" @click="scEditorOpen = false">完成</button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.kb-panel {
  position: fixed;
  left: 0;
  right: 0;
  bottom: 0;
  z-index: 35;
  background: rgba(12, 12, 15, 0.95);
  border-top: 1px solid rgba(255, 255, 255, 0.3);
  color: #f4f4f5;
  padding: 5px 6px calc(5px + env(safe-area-inset-bottom));
  display: flex;
  flex-direction: column;
  gap: 5px;
  user-select: none;
}

.kb-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  overflow-x: auto;
  scrollbar-width: none;
}
.kb-bar::-webkit-scrollbar {
  display: none;
}

.kb-mode-tabs {
  display: flex;
  border: 1px solid rgba(255, 255, 255, 0.24);
  border-radius: 2px;
  overflow: hidden;
  flex-shrink: 0;
}

.kb-tab {
  padding: 4px 8px;
  font-size: 11px;
  font-weight: 700;
  color: #a1a1aa;
  background: transparent;
  white-space: nowrap;
}
.kb-tab.active {
  background: #f4f4f5;
  color: #09090b;
}

.kb-view-controls {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-shrink: 0;
}

.kb-ctrl-btn {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  padding: 4px 7px;
  font-size: 10.5px;
  font-weight: 700;
  border: 1px solid rgba(255, 255, 255, 0.22);
  border-radius: 2px;
  color: #e4e4e7;
  background: rgba(255, 255, 255, 0.05);
  white-space: nowrap;
}
.kb-ctrl-btn.icon {
  padding: 4px 6px;
}
.kb-ctrl-btn.active {
  background: #f4f4f5;
  color: #09090b;
  border-color: #f4f4f5;
}

.kb-zoom {
  font-size: 10.5px;
  color: #a1a1aa;
  min-width: 28px;
  text-align: center;
}

.kb-close-btn {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 4px 8px;
  font-size: 11px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  border-radius: 2px;
  color: #d4d4d8;
  flex-shrink: 0;
}

.kb-phone-body,
.kb-pc-body {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.kb-pc-toolbar {
  display: flex;
  align-items: center;
  gap: 5px;
}

.kb-strip {
  display: flex;
  align-items: center;
  gap: 4px;
  overflow-x: auto;
  scrollbar-width: none;
  padding-bottom: 1px;
}
.kb-strip::-webkit-scrollbar {
  display: none;
}
.flex-1 {
  flex: 1;
  min-width: 0;
}

.kb-chip {
  padding: 4px 8px;
  font-size: 10.5px;
  font-weight: 600;
  border: 1px solid rgba(255, 255, 255, 0.22);
  border-radius: 2px;
  color: #e4e4e7;
  background: rgba(255, 255, 255, 0.06);
  white-space: nowrap;
  flex-shrink: 0;
}
.kb-chip:active {
  background: #f4f4f5;
  color: #09090b;
}
.kb-chip.danger {
  border-color: #f4f4f5;
  color: #fff;
}

.kb-mod-badge {
  padding: 3px 6px;
  font-size: 10px;
  font-weight: 800;
  border-radius: 2px;
  background: #f4f4f5;
  color: #09090b;
  white-space: nowrap;
  flex-shrink: 0;
}
.kb-mod-badge.locked {
  outline: 1px solid #f4f4f5;
  outline-offset: 1px;
}

.kb-page-btn {
  padding: 4px 8px;
  font-size: 10.5px;
  font-weight: 700;
  border: 1px solid rgba(255, 255, 255, 0.34);
  border-radius: 2px;
  color: #f4f4f5;
  background: rgba(255, 255, 255, 0.08);
  white-space: nowrap;
  flex-shrink: 0;
}
.kb-page-btn.active {
  background: #f4f4f5;
  color: #09090b;
}

.kb-phone-row {
  display: flex;
  gap: 5px;
  align-items: center;
}

.kb-phone-input {
  flex: 1;
  min-width: 0;
  height: 36px;
  padding: 0 10px;
  border-radius: 2px;
  border: 1px solid rgba(255, 255, 255, 0.35);
  background: #09090b;
  color: #f4f4f5;
  font-size: 13px;
  outline: none;
}
.kb-phone-input:focus {
  border-color: #f4f4f5;
}

.kb-action {
  height: 36px;
  padding: 0 11px;
  border-radius: 2px;
  border: 1px solid rgba(255, 255, 255, 0.25);
  background: rgba(255, 255, 255, 0.08);
  color: #f4f4f5;
  font-size: 12px;
  font-weight: 700;
  white-space: nowrap;
}
.kb-action.primary {
  background: #f4f4f5;
  color: #09090b;
  border-color: #f4f4f5;
}
.kb-action:active {
  opacity: 0.78;
}

.kb-rows {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.kb-row {
  display: flex;
  gap: 3px;
  width: 100%;
}

.kb-key {
  height: 34px;
  min-width: 0;
  padding: 0 2px;
  border-radius: 2px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: rgba(31, 31, 36, 0.92);
  color: #f4f4f5;
  font-size: 11px;
  font-weight: 600;
  display: flex;
  align-items: center;
  justify-content: center;
  touch-action: none;
  overflow: hidden;
  white-space: nowrap;
}
.kb-key.is-mod {
  background: rgba(24, 24, 28, 0.96);
  border-color: rgba(255, 255, 255, 0.3);
  font-size: 10.5px;
}
.kb-key.active {
  background: #e4e4e7;
  color: #09090b;
}
.kb-key.mod-armed {
  background: rgba(244, 244, 245, 0.85);
  color: #09090b;
  border-color: #f4f4f5;
}
.kb-key.mod-locked {
  background: #f4f4f5;
  color: #09090b;
  border-color: #f4f4f5;
  box-shadow: inset 0 -2px 0 #09090b;
}

@media (max-height: 460px) {
  .kb-key {
    height: 30px;
    font-size: 10.5px;
  }
}

.kb-sc-modal {
  width: min(500px, 95vw);
  max-height: 86vh;
  overflow-y: auto;
  color: var(--ink-1);
}
.kb-sc-list {
  max-height: 150px;
  overflow-y: auto;
  border: 1px solid var(--line);
  background: var(--bg-0);
  margin-bottom: 10px;
}
.kb-sc-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 5px 8px;
  border-bottom: 1px solid var(--line);
  font-size: 11.5px;
}
.kb-sc-row:last-child { border-bottom: none; }
.kb-sc-code { font-size: 10px; color: var(--ink-3); margin-left: 6px; }
.kb-sc-add {
  border-top: 1px solid var(--line);
  padding-top: 8px;
}
.kb-sc-seq {
  min-height: 28px;
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  align-items: center;
  padding: 4px 6px;
  border: 1px solid var(--line);
  background: var(--bg-0);
  margin-bottom: 6px;
}
.kb-sc-pill {
  padding: 2px 6px;
  border: 1px solid var(--ink-1);
  border-radius: 2px;
  font-size: 10.5px;
  cursor: pointer;
}
.kb-sc-palette {
  max-height: 150px;
  overflow-y: auto;
  padding-right: 4px;
}
.kb-sc-keys {
  display: flex;
  flex-wrap: wrap;
  gap: 3px;
}
.kb-sc-key {
  min-width: 30px;
  height: 24px;
  padding: 0 6px;
  border-radius: 2px;
  border: 1px solid var(--line-strong);
  background: var(--bg-2);
  color: var(--ink-1);
  font-size: 10.5px;
  font-weight: 600;
}
.kb-sc-key.active {
  background: var(--primary-bg);
  color: var(--primary-fg);
  border-color: var(--primary-bg);
}
</style>
