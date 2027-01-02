export interface KeyGroup {
  title: string;
  keys: Array<[string, string]>;
}

export const COMBO_KEY_GROUPS: KeyGroup[] = [
  {
    title: '修饰 / 控制',
    keys: [
      ['Ctrl', 'ControlLeft'], ['Shift', 'ShiftLeft'], ['Alt', 'AltLeft'], ['Win', 'MetaLeft'],
      ['Esc', 'Escape'], ['Tab', 'Tab'], ['Space', 'Space'], ['Enter', 'Enter'],
      ['⌫', 'Backspace'], ['Del', 'Delete'], ['↑', 'ArrowUp'], ['↓', 'ArrowDown'],
      ['←', 'ArrowLeft'], ['→', 'ArrowRight'], ['Home', 'Home'], ['End', 'End'],
      ['PgUp', 'PageUp'], ['PgDn', 'PageDown'], ['Ins', 'Insert'],
    ],
  },
  {
    title: '字母 A–Z',
    keys: 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'.split('').map((ch) => [ch, `Key${ch}`] as [string, string]),
  },
  {
    title: '数字 0–9',
    keys: '1234567890'.split('').map((ch) => [ch, `Digit${ch}`] as [string, string]),
  },
  {
    title: '功能键 F1–F12',
    keys: Array.from({ length: 12 }, (_, i) => [`F${i + 1}`, `F${i + 1}`] as [string, string]),
  },
];

export const COMBO_KEY_GROUPS_WITH_MOUSE: KeyGroup[] = [
  ...COMBO_KEY_GROUPS,
  {
    title: '鼠标键',
    keys: [
      ['LMB', 'mouse:0'],
      ['RMB', 'mouse:2'],
      ['MMB', 'mouse:1'],
    ],
  },
];

const LABEL_MAP: Record<string, string> = {};
for (const g of COMBO_KEY_GROUPS_WITH_MOUSE) {
  for (const [lbl, code] of g.keys) {
    LABEL_MAP[code] = lbl;
  }
}

export function keyCodeToLabel(code: string): string {
  return LABEL_MAP[code] || code.replace(/^Key/, '').replace(/^Digit/, '').replace(/Left$/, '');
}

export function formatComboLabel(codes: string[]): string {
  return codes.map((c) => keyCodeToLabel(c)).join('+');
}
