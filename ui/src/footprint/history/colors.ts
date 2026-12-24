import type { FootprintSafety } from "../../router/types";
import { SAFETY_COLOR } from "../shared/safety";

/** Tip fill / ring: the validated safety colors (keep tips also carry the hatch). */
export function tipColor(s: FootprintSafety): string {
  return SAFETY_COLOR[s];
}

// A 1.6 px keep-colored line (#625b50) disappears on the dark surface, so keep
// branch *lines* use the mockup's lighter neutral; the tip keeps the validated
// color + hatch, and the label/hover card carry the text.
const KEEP_LINE = "#8a8172";

export function lineColor(s: FootprintSafety): string {
  return s === "keep" ? KEEP_LINE : SAFETY_COLOR[s];
}
