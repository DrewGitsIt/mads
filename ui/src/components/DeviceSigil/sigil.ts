/**
 * A device's sigil pattern (docs/MESH-MODE-DESIGN.md, "Device identity"):
 * a 5×5 symmetric mark derived from the device's key fingerprint, the same
 * on every viewer with nothing stored. The phone draws the same marks, so
 * this is a spec, pinned by sigil.test.ts's vectors — change it and every
 * device's mark changes everywhere.
 *
 * 1. For attempt a = 0..7: seed = FNV-1a 32 of `${fingerprint}#${a}` (its
 *    UTF-8 bytes; a fingerprint is ASCII).
 * 2. Bits: block k = 1, 2, ... is fmix32(seed XOR (k × 0x9E3779B9 mod 2³²))
 *    (murmur3's finaliser), read least significant bit first.
 * 3. Fill the left three columns row by row (row 0 col 0, row 0 col 1, ...),
 *    one bit per cell: 15 cells.
 * 4. Keep the first attempt with 6 to 10 cells set (not near-empty, not a
 *    block); after 8 attempts, the last.
 * 5. Mirror: column c is also set at column 4 − c.
 */

export const SIGIL_GRID = 5;

const HALF = Math.ceil(SIGIL_GRID / 2);
const MIN_SET = 6;
const MAX_SET = 10;
const ATTEMPTS = 8;

function fnv1a(s: string): number {
  let h = 0x811c9dc5;
  for (const byte of new TextEncoder().encode(s)) {
    h ^= byte;
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h >>> 0;
}

function fmix32(h: number): number {
  h ^= h >>> 16;
  h = Math.imul(h, 0x85ebca6b);
  h ^= h >>> 13;
  h = Math.imul(h, 0xc2b2ae35);
  h ^= h >>> 16;
  return h >>> 0;
}

function bitAt(seed: number, i: number): number {
  const k = Math.floor(i / 32) + 1;
  const block = fmix32((seed ^ Math.imul(k, 0x9e3779b9)) >>> 0);
  return (block >>> i % 32) & 1;
}

const cache = new Map<string, readonly boolean[]>();

/** The sigil's cells, row-major (SIGIL_GRID × SIGIL_GRID), true where set. */
export function sigilCells(fingerprint: string): readonly boolean[] {
  const hit = cache.get(fingerprint);
  if (hit) return hit;
  let half: boolean[] = [];
  for (let a = 0; a < ATTEMPTS; a++) {
    const seed = fnv1a(`${fingerprint}#${a}`);
    half = Array.from({ length: SIGIL_GRID * HALF }, (_, i) => bitAt(seed, i) === 1);
    const set = half.filter(Boolean).length;
    if (set >= MIN_SET && set <= MAX_SET) break;
  }
  const cells: boolean[] = [];
  for (let r = 0; r < SIGIL_GRID; r++) {
    for (let c = 0; c < SIGIL_GRID; c++) cells.push(half[r * HALF + Math.min(c, SIGIL_GRID - 1 - c)]);
  }
  cache.set(fingerprint, cells);
  return cells;
}
