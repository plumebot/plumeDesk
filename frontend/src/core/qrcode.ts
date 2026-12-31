// Pure offline ISO/IEC 18004 QR Code SVG generator (Byte mode, ECC Level L, V1-V10).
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

interface QRBlockGroup {
  count: number;
  dataLen: number;
}

interface QRSpec {
  size: number;
  cap: number; // total data codewords
  ec: number; // EC codewords per block
  groups: QRBlockGroup[];
  align: number[];
}

// ISO/IEC 18004 Table 9 — ECC Level L, versions 1–10.
const SPECS: Array<QRSpec | null> = [
  null,
  { size: 21, cap: 19, ec: 7, groups: [{ count: 1, dataLen: 19 }], align: [] },
  { size: 25, cap: 34, ec: 10, groups: [{ count: 1, dataLen: 34 }], align: [6, 18] },
  { size: 29, cap: 55, ec: 15, groups: [{ count: 1, dataLen: 55 }], align: [6, 22] },
  { size: 33, cap: 80, ec: 20, groups: [{ count: 1, dataLen: 80 }], align: [6, 26] },
  { size: 37, cap: 108, ec: 26, groups: [{ count: 1, dataLen: 108 }], align: [6, 30] },
  { size: 41, cap: 136, ec: 18, groups: [{ count: 2, dataLen: 68 }], align: [6, 34] },
  { size: 45, cap: 156, ec: 20, groups: [{ count: 2, dataLen: 78 }], align: [6, 22, 38] },
  { size: 49, cap: 194, ec: 24, groups: [{ count: 2, dataLen: 97 }], align: [6, 24, 42] },
  { size: 53, cap: 232, ec: 30, groups: [{ count: 2, dataLen: 116 }], align: [6, 26, 46] },
  { size: 57, cap: 274, ec: 18, groups: [{ count: 2, dataLen: 68 }, { count: 2, dataLen: 69 }], align: [6, 28, 50] },
];

function bchFormat(fmt: number): number {
  let d = fmt << 10;
  const g = 0x537;
  for (let i = 14; i >= 10; i--) {
    if ((d >> i) & 1) d ^= g << (i - 10);
  }
  return ((fmt << 10) | d) ^ 0x5412;
}

function bchVersion(ver: number): number {
  let d = ver << 12;
  const g = 0x1f25;
  for (let i = 17; i >= 12; i--) {
    if ((d >> i) & 1) d ^= g << (i - 12);
  }
  return (ver << 12) | d;
}

export function encodeMatrix(text: string): number[][] {
  const bytes = Array.from(new TextEncoder().encode(text));
  let v = 1;
  while (v <= 10) {
    const countBits = v <= 9 ? 8 : 16;
    const overheadBytes = Math.ceil((4 + countBits) / 8);
    if (bytes.length + overheadBytes <= (SPECS[v] as QRSpec).cap) break;
    v++;
  }
  if (v > 10) {
    throw new Error(`QR data too long (${bytes.length} bytes, max 271 bytes)`);
  }
  const spec = SPECS[v] as QRSpec;
  const N = spec.size;
  const countBits = v <= 9 ? 8 : 16;
  const bits: number[] = [];
  const push = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i--) bits.push((val >> i) & 1);
  };

  push(0b0100, 4);
  push(bytes.length, countBits);
  bytes.forEach((b) => push(b, 8));
  for (let i = 0; i < 4 && bits.length < spec.cap * 8; i++) bits.push(0);
  while (bits.length % 8 !== 0) bits.push(0);

  const data: number[] = [];
  for (let i = 0; i < bits.length; i += 8) {
    let b = 0;
    for (let j = 0; j < 8; j++) b = (b << 1) | bits[i + j];
    data.push(b);
  }
  const pads = [0xec, 0x11];
  let padIdx = 0;
  while (data.length < spec.cap) {
    data.push(pads[padIdx % 2]);
    padIdx++;
  }

  // Split data codewords into RS blocks and interleave (supports multi-group specs like V10).
  const dataBlocks: number[][] = [];
  const ecBlocks: number[][] = [];
  let offset = 0;
  let maxDataLen = 0;
  for (const grp of spec.groups) {
    for (let i = 0; i < grp.count; i++) {
      const blk = data.slice(offset, offset + grp.dataLen);
      offset += grp.dataLen;
      dataBlocks.push(blk);
      ecBlocks.push(rsEncode(blk, spec.ec));
      if (blk.length > maxDataLen) maxDataLen = blk.length;
    }
  }
  const codewords: number[] = [];
  for (let i = 0; i < maxDataLen; i++) {
    for (const blk of dataBlocks) {
      if (i < blk.length) codewords.push(blk[i]);
    }
  }
  for (let i = 0; i < spec.ec; i++) {
    for (const ec of ecBlocks) {
      codewords.push(ec[i]);
    }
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
  // Fixed dark module (ISO/IEC 18004 Section 7.9).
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

  // Reserve format info areas.
  for (let i = 0; i < 9; i++) {
    if (!fixed[8][i]) setM(8, i, 0);
    if (!fixed[i][8]) setM(i, 8, 0);
  }
  for (let i = 0; i < 8; i++) {
    setM(8, N - 1 - i, 0);
  }
  for (let i = 0; i < 7; i++) {
    setM(N - 1 - i, 8, 0);
  }

  // Reserve and place version info for V7+.
  if (v >= 7) {
    const vBits = bchVersion(v);
    for (let i = 0; i < 18; i++) {
      const bit = (vBits >> i) & 1;
      const a = Math.floor(i / 3);
      const b = i % 3;
      setM(N - 11 + b, a, bit);
      setM(a, N - 11 + b, bit);
    }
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

  // Format information: ECC Level L (01) | Mask 0 (000) -> 0b01000.
  // ISO/IEC 18004 Section 7.9 places MSB (bit 14) first.
  const fmt = bchFormat(0b01000);
  const fbit = (msbIdx: number) => (fmt >> msbIdx) & 1;

  // Copy 1 (top-left finder): (8,0..5) = bit 14..9, (8,7) = 8, (8,8) = 7, (7,8) = 6, (5..0,8) = 5..0
  for (let i = 0; i < 6; i++) setM(8, i, fbit(14 - i));
  setM(8, 7, fbit(8));
  setM(8, 8, fbit(7));
  setM(7, 8, fbit(6));
  for (let i = 0; i < 6; i++) setM(5 - i, 8, fbit(5 - i));

  // Copy 2 (bottom-left 7 bits = bit 14..8; preserves fixed dark module at (N-8, 8))
  for (let i = 0; i < 7; i++) setM(N - 1 - i, 8, fbit(14 - i));
  // Copy 2 (top-right 8 bits = bit 7..0 at (8, N-8..N-1))
  for (let i = 0; i < 8; i++) setM(8, N - 8 + i, fbit(7 - i));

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
