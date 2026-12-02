import { useAppliedTheme } from "../../utils/useAppliedTheme";
import { palettes, type PaletteName } from "../../tokens/palettes";
import styles from "./DeviceSigil.module.css";
import { SIGIL_GRID, sigilCells } from "./sigil";

/** What a sigil is drawn from: a peer as GET /peers lists it, or just a name. */
export interface SigilDevice {
  name: string;
  /** Its key: the pattern. A row from before pairing has none; its name stands in. */
  fingerprint?: string;
  /** Its palette, as its hello reported it: the colour. */
  remote?: { palette?: string };
}

export interface DeviceSigilProps {
  device: SigilDevice;
  /** The device isn't answering: its sessions are last-known. */
  stale?: boolean;
}

const SIZE = 14;
const PAD = SIZE * 0.12;
const CELL = (SIZE - PAD * 2) / SIGIL_GRID;
// Neighbouring cells overlap by this much, so no hairline of the tile shows
// between them at fractional pixel positions.
const SEAM = 0.03;

const isPalette = (p: string | undefined): p is PaletteName => !!p && Object.hasOwn(palettes, p);

/**
 * A device's colour and the ink drawn on it: its palette's accent and
 * accent-ink in this window's light or dark, or neutral for a palette this
 * build doesn't know (a newer device's), or none.
 */
export function useDeviceColours(palette: string | undefined): { fill: string; ink: string } {
  const theme = useAppliedTheme();
  const tokens = isPalette(palette) ? palettes[palette][theme] : undefined;
  return { fill: tokens?.accent ?? "var(--text3)", ink: tokens?.accentInk ?? "var(--bg0)" };
}

/**
 * Another device's mark (docs/MESH-MODE-DESIGN.md, "Device identity"): its
 * pattern from its key, its colour that device's own palette accent in this
 * window's light or dark. Decorative: whatever shows it says the device's
 * name in words (a tooltip, a label).
 */
export function DeviceSigil({ device, stale }: DeviceSigilProps) {
  const { fill, ink } = useDeviceColours(device.remote?.palette);
  const cells = sigilCells(device.fingerprint ?? device.name);
  return (
    <span className={[styles.sigil, stale && styles.stale].filter(Boolean).join(" ")} aria-hidden="true" data-device-sigil="">
      <svg width={SIZE} height={SIZE} viewBox={`0 0 ${SIZE} ${SIZE}`}>
        <rect width={SIZE} height={SIZE} rx={SIZE * 0.24} fill={fill} />
        <g fill={ink} shapeRendering="crispEdges">
          {cells.map((on, i) =>
            on ? (
              <rect
                key={i}
                x={PAD + (i % SIGIL_GRID) * CELL}
                y={PAD + Math.floor(i / SIGIL_GRID) * CELL}
                width={CELL + SEAM}
                height={CELL + SEAM}
              />
            ) : null,
          )}
        </g>
      </svg>
    </span>
  );
}
