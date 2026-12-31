/// <reference types="vite/client" />

declare module '*.vue' {
  import type { DefineComponent } from 'vue';
  const component: DefineComponent<Record<string, never>, Record<string, never>, unknown>;
  export default component;
}

declare module './core/rtc.js';
declare module './core/input_pc.js';
declare module './core/input_touch.js';
declare module './core/input_gamepad.js';
declare module './core/file_transfer.js';
declare module './core/keymap_editor.js';
declare module '../core/rtc.js';
declare module '../core/input_pc.js';
declare module '../core/input_touch.js';
declare module '../core/input_gamepad.js';
declare module '../core/file_transfer.js';
declare module '../core/keymap_editor.js';
declare module '@/core/rtc.js';
declare module '@/core/input_pc.js';
declare module '@/core/input_touch.js';
declare module '@/core/input_gamepad.js';
declare module '@/core/file_transfer.js';
declare module '@/core/keymap_editor.js';
