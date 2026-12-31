// Pure offline ISO/IEC 18004 QR Code SVG generator (Byte mode, ECC Level L, V1-V6).
// Zero external network dependencies.

const EXP = new Array<number>(512);
const LOG = new Array<number>(256);
let x = 1;
for (let i = 0; i < 255; i++) {
  EXP[i] = x;
  LOG[x] = i;
  x <<= 1;
  if (x & 256) x ^= 0x11d;
}
for (let i = 255; i < 512; i++) {
  EXP[i] = EXP[i - 255];
}

function gfMul(a: number, b: number): number {
  return a === 0 || b === 0 ? 0 : EXP[LOG[a] + LOG[b]];
}

function rsPoly(ecLen: number): number[] {
  let p = [1];
  for (let i = 0; i < ecLen; i++) {
    const np = new Array<number>(p.length + 1).fill(0);
    for (let j = 0; j < p.length; j++) {
      np[j] ^= p[j];
      np[j + 1] ^= gfMul(p[j], EXP[i]);
    }
    p = np;
  }
  return p;
}

function rsEncode(data: number[], ecLen: number): number[] {
  const gen = rsPoly(ecLen);
  const res = data.concat(new Array<number>(ecLen).fill(0));
  for (let i = 0; i < data.length; i++) {
    const f = res[i];
    if (f !== 0) {
      for (let j = 0; j < gen.length; j++) {
        res[i + j] ^= gfMul(gen[j], f);
      }
    }
  }
  return res.slice(data.length);
}

interface QRSpec {
  size: number;
  cap: number;
  ec: number;
  blocks: number;
  align: number[];
}

const SPECS: Array<QRSpec | null> = [
  null,
  { size: 21, cap: 19, ec: 7, blocks: 1, align: [] },
  { size: 25, cap: 34, ec: 10, blocks: 1, align: [6, 18] },
  { size: 29, cap: 55, ec: 15, blocks: 1, align: [6, 22] },
  { size: 33, cap: 80, ec: 20, blocks: 1, align: [6, 26] },
  { size: 37, cap: 108, ec: 26, blocks: 1, align: [6, 30] },
  { size: 41, cap: 136, ec: 18, blocks: 2, align: [6, 34] },
];

function bchFormat(fmt: number): number {
  let d = fmt << 10;
  const g = 0x537;
  for (let i = 14; i >= 10; i--) {
    if ((d >> i) & 1) d ^= g << (i - 10);
  }
  return ((fmt << 10) | d) ^ 0x5412;
}

function encodeMatrix(text: string): number[][] {
  const bytes = Array.from(new TextEncoder().encode(text));
  let v = 1;
  while (v <= 6 && bytes.length + 2 > (SPECS[v] as QRSpec).cap) v++;
  if (v > 6) v = 6;
  const spec = SPECS[v] as QRSpec;
  const N = spec.size;
  const raw = bytes.slice(0, spec.cap - 2);
  const bits: number[] = [];
  const push = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i--) bits.push((val >> i) & 1);
  };

  push(0b0100, 4);
  push(raw.length, 8);
  raw.forEach((b) => push(b, 8));
  for (let i = 0; i < 4 && bits.length < spec.cap * 8; i++) bits.push(0);
  while (bits.length % 8 !== 0) bits.push(0);

  const data: number[] = [];
  for (let i = 0; i < bits.length; i += 8) {
    let b = 0;
    for (let j = 0; j < 8; j++) b = (b << 1) | bits[i + j];
    data.push(b);
  }
  const pads = [0xec, 0x11];
  while (data.length < spec.cap) data.push(pads[data.length % 2]);

  let codewords: number[];
  if (spec.blocks === 1) {
    codewords = data.concat(rsEncode(data, spec.ec));
  } else {
    const half = data.length / 2;
    const b1 = data.slice(0, half);
    const b2 = data.slice(half);
    const e1 = rsEncode(b1, spec.ec);
    const e2 = rsEncode(b2, spec.ec);
    codewords = [];
    for (let i = 0; i < half; i++) codewords.push(b1[i], b2[i]);
    for (let i = 0; i < spec.ec; i++) codewords.push(e1[i], e2[i]);
  }

  const mat: number[][] = Array.from({ length: N }, () => new Array<number>(N).fill(0));
  const fixed: boolean[][] = Array.from({ length: N }, () => new Array<boolean>(N).fill(false));
  const setM = (r: number, c: number, val: boolean | number) => {
    if (r >= 0 && c >= 0 && r < N && c < N) {
      mat[r][c] = val ? 1 : 0;
      fixed[r][c] = true;
    }
  };
  const finder = (r0: number, c0: number) => {
    for (let r = -1; r <= 7; r++) {
      for (let c = -1; c <= 7; c++) {
        const inside = r >= 0 && r <= 6 && c >= 0 && c <= 6;
        const dark =
          inside &&
          (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
        setM(r0 + r, c0 + c, dark);
      }
    }
  };

  finder(0, 0);
  finder(0, N - 7);
  finder(N - 7, 0);
  for (let i = 8; i < N - 8; i++) {
    setM(6, i, i % 2 === 0);
    setM(i, 6, i % 2 === 0);
  }
  setM(N - 8, 8, 1);

  for (const ar of spec.align) {
    for (const ac of spec.align) {
      if (fixed[ar][ac]) continue;
      for (let r = -2; r <= 2; r++) {
        for (let c = -2; c <= 2; c++) {
          setM(ar + r, ac + c, Math.max(Math.abs(r), Math.abs(c)) !== 1);
        }
      }
    }
  }

  for (let i = 0; i < 9; i++) {
    if (!fixed[8][i]) setM(8, i, 0);
    if (!fixed[i][8]) setM(i, 8, 0);
  }
  for (let i = 0; i < 8; i++) {
    setM(8, N - 1 - i, 0);
    setM(N - 1 - i, 8, 0);
  }

  const cwBits: number[] = [];
  codewords.forEach((cw) => {
    for (let i = 7; i >= 0; i--) cwBits.push((cw >> i) & 1);
  });

  let bi = 0;
  let up = true;
  for (let col = N - 1; col > 0; col -= 2) {
    if (col === 6) col--;
    for (let k = 0; k < N; k++) {
      const r = up ? N - 1 - k : k;
      for (let dc = 0; dc < 2; dc++) {
        const c = col - dc;
        if (fixed[r][c]) continue;
        const bit = bi < cwBits.length ? cwBits[bi++] : 0;
        mat[r][c] = bit ^ ((r + c) % 2 === 0 ? 1 : 0);
      }
    }
    up = !up;
  }

  const fmt = bchFormat(0b01000);
  for (let i = 0; i < 6; i++) setM(8, i, (fmt >> i) & 1);
  setM(8, 7, (fmt >> 6) & 1);
  setM(8, 8, (fmt >> 7) & 1);
  setM(7, 8, (fmt >> 8) & 1);
  for (let i = 9; i < 15; i++) setM(14 - i, 8, (fmt >> i) & 1);
  for (let i = 0; i < 8; i++) setM(N - 1 - i, 8, (fmt >> i) & 1);
  for (let i = 8; i < 15; i++) setM(8, N - 15 + i, (fmt >> i) & 1);

  return mat;
}

export function generateQRSvg(text: string): string {
  const mat = encodeMatrix(text);
  const n = mat.length;
  const q = 2;
  let path = '';
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (mat[r][c]) path += `M${c + q},${r + q}h1v1h-1z`;
    }
  }
  const size = n + q * 2;
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges"><rect width="100%" height="100%" fill="#ffffff"/><path d="${path}" fill="#09090b"/></svg>`;
}
