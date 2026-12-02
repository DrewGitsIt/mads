import { useAppliedTheme } from "../../features/settings/theme/useAppliedTheme";
import { palettes, type PaletteName } from "../../tokens/palettes";
import styles from "./DeviceSigil.module.css";
import { SIGIL_GRID, sigilCells } from "./sigil";

export interface DeviceSigilProps {
  /** The device's key fingerprint: the pattern. */
  fingerprint: string;
  /** The palette chosen on that device (its hello's `palette`): the colour. */
  palette?: string;
  /** The device isn't answering: its sessions are last-known. */
  stale?: boolean;
  size?: number;
}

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
 * window's light or dark. A palette this build doesn't know (a newer
 * device's), or none, is drawn neutral. Decorative: whatever shows it says
 * the device's name in words (a tooltip, a label).
 */
export function DeviceSigil({ fingerprint, palette, stale, size = 14 }: DeviceSigilProps) {
  const { fill, ink } = useDeviceColours(palette);
  const pad = size * 0.12;
  const cell = (size - pad * 2) / SIGIL_GRID;
  const cells = sigilCells(fingerprint);
  return (
    <span className={[styles.sigil, stale && styles.stale].filter(Boolean).join(" ")} aria-hidden="true" data-device-sigil="">
      <svg width={size} height={size} viewBox={`0 0 ${size} ${size}`} shapeRendering="crispEdges">
        <rect width={size} height={size} rx={size * 0.24} fill={fill} />
        {cells.map((on, i) =>
          on ? (
            <rect
              key={i}
              x={pad + (i % SIGIL_GRID) * cell}
              y={pad + Math.floor(i / SIGIL_GRID) * cell}
              width={cell + 0.03}
              height={cell + 0.03}
              fill={ink}
            />
          ) : null,
        )}
      </svg>
    </span>
  );
}
