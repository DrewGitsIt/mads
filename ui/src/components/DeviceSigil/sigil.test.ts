import { describe, expect, it } from "vitest";
import { SIGIL_GRID, sigilCells } from "./sigil";

const rows = (fp: string) => {
  const c = sigilCells(fp);
  return Array.from({ length: SIGIL_GRID }, (_, r) =>
    c
      .slice(r * SIGIL_GRID, (r + 1) * SIGIL_GRID)
      .map((on) => (on ? "#" : "."))
      .join(""),
  ).join(" ");
};

describe("sigilCells", () => {
  // The spec's vectors: every device draws these marks (the phone included),
  // so a change here changes every device's mark everywhere.
  it.each([
    ["ZKLYCEWKDO64V6WCGGZZUI64JWTYN37YCR6E44VZQB3YLL7OJC5Q", "##.## #.#.# .###. ..... #####"],
    ["HYR6QFQAHFMUUM4JJ5SWJYNRGSF326QARDKCYSWLOPXK5VM4ACOQ", "#...# #.#.# .#.#. ..... #####"],
    ["FZ6SYA5JKB5OEZPM6W2TK2EFUUZZHIQCTUSBHFEZOJS2DIS257DA", "#.#.# ##### ##### #.#.# ....."],
    ["", "#.#.# .###. ..... .#.#. #.#.#"],
  ])("%s", (fp, want) => {
    expect(rows(fp)).toBe(want);
  });

  it("is mirrored and neither near-empty nor a block", () => {
    for (let i = 0; i < 500; i++) {
      const c = sigilCells(`FP${i}`);
      let half = 0;
      for (let r = 0; r < SIGIL_GRID; r++) {
        for (let col = 0; col < SIGIL_GRID; col++) {
          expect(c[r * SIGIL_GRID + col]).toBe(c[r * SIGIL_GRID + SIGIL_GRID - 1 - col]);
          if (col < 3 && c[r * SIGIL_GRID + col]) half++;
        }
      }
      // After 8 attempts the last stands, so this holds for nearly all.
      if (half < 6 || half > 10) expect(i).toBe(-1);
    }
  });

  it("tells different devices apart", () => {
    const seen = new Set(Array.from({ length: 200 }, (_, i) => rows(`DEVICE${i}`)));
    expect(seen.size).toBeGreaterThan(195);
  });
});
