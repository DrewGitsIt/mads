import { useRef } from "react";
import { Switch } from "../../../components/Switch/Switch";
import { NumberField } from "../../../components/NumberField/NumberField";
import { SegmentedControl, type SegmentedOption } from "../../../components/SegmentedControl/SegmentedControl";
import {
  MAX_STREAM_WPM,
  MIN_STREAM_WPM,
  STREAM_WPM_PRESETS,
  clampWpm,
  normalizeStreamSpeed,
} from "../../../conversation/streaming/streamSpeed";
import { optionsWith } from "../settingHelpers";
import { SettingRow } from "../SettingRow";
import { SettingsCard } from "../SettingsCard";
import { PalettePicker } from "./PalettePicker";
import type { UseConfig } from "../state/useConfig";
import { applyMotion } from "../theme/applyMotion";
import { applyTheme } from "../theme/applyTheme";
import type { ExportFormat, PaletteName, StreamSpeed, ThemeMode } from "../../../router/types";
import styles from "./AppearanceSection.module.css";

// Option labels are display-only; the stored values are the lowercase enums.
const THEMES: SegmentedOption<ThemeMode>[] = [
  { value: "dark", label: "Dark" },
  { value: "light", label: "Light" },
  { value: "system", label: "System" },
];
// display_mode is a plain string in the Go contract (no Valid()), so the
// choices live here; an unrecognized stored value stays visible (optionsWith).
const DENSITIES: SegmentedOption[] = [
  { value: "comfortable", label: "Comfortable" },
  { value: "compact", label: "Compact" },
];
// reduce_motion is a boolean; "system" (false) defers to the OS setting.
const REDUCE_MOTION: SegmentedOption<"system" | "on">[] = [
  { value: "system", label: "System" },
  { value: "on", label: "On" },
];
const STREAM_SPEEDS: SegmentedOption<StreamSpeed>[] = [
  { value: "off", label: "As sent" },
  { value: "slow", label: "Slow" },
  { value: "fast", label: "Fast" },
  { value: "custom", label: "Custom" },
];

// export_format is "" until a format is chosen; "ask" is that unset state's label.
const EXPORT_FORMATS: SegmentedOption<"ask" | "md" | "json">[] = [
  { value: "ask", label: "Ask" },
  { value: "md", label: "Markdown" },
  { value: "json", label: "JSON" },
];

function streamSpeedHint(speed: StreamSpeed, wpm: number): string {
  switch (speed) {
    case "slow":
      return `Reveals replies at ${STREAM_WPM_PRESETS.slow} words per minute.`;
    case "fast":
      return `Reveals replies at ${STREAM_WPM_PRESETS.fast} words per minute.`;
    case "custom":
      return `Reveals replies at ${wpm} words per minute.`;
    default:
      return "Shows replies as fast as the agent sends them.";
  }
}

export interface AppearanceSectionProps {
  config: UseConfig;
}

/** Theme, palette, density, motion and streaming — each applies live on click and persists only its own field (HANDOFF §5). */
export function AppearanceSection({ config }: AppearanceSectionProps) {
  const { draft, saved, saveFields } = config;
  // The hover try-on reverts to whatever is saved when the pointer leaves —
  // including a palette clicked a moment ago (saveFields is optimistic).
  const savedRef = useRef(saved);
  savedRef.current = saved;
  if (!draft || !saved) return null;
  const speed = normalizeStreamSpeed(draft.stream_speed);

  // Each picker persists only its own field (saveFields), so a theme click
  // never commits someone's half-finished General edits along with it.
  const choosePalette = async (palette: PaletteName) => {
    applyTheme(draft.theme, palette);
    const ok = await saveFields({ palette });
    if (!ok) applyTheme(saved.theme, saved.palette);
  };

  const previewPalette = (palette: PaletteName | null) => {
    const current = savedRef.current;
    if (current) applyTheme(current.theme, palette ?? current.palette);
  };

  const chooseTheme = async (theme: ThemeMode) => {
    applyTheme(theme, draft.palette);
    const ok = await saveFields({ theme });
    if (!ok) applyTheme(saved.theme, saved.palette);
  };

  const chooseReduceMotion = async (reduce_motion: boolean) => {
    applyMotion(reduce_motion);
    const ok = await saveFields({ reduce_motion });
    if (!ok) applyMotion(saved.reduce_motion);
  };

  const chooseDensity = (display_mode: string) => saveFields({ display_mode });

  const chooseStreamSpeed = (stream_speed: StreamSpeed) => saveFields({ stream_speed });

  // NumberField commits on blur/Enter only (live={false}) — saving every
  // keystroke would clamp "3" to the minimum before "350" is finished.
  const chooseExportFormat = (v: "ask" | "md" | "json") =>
    saveFields({ export_format: (v === "ask" ? "" : v) satisfies ExportFormat });

  const commitWpm = (stream_wpm: number) => saveFields({ stream_wpm });

  return (
    <div className={styles.panel}>
      <SettingsCard>
        <SettingRow label="Theme" labelId="theme-label">
          <SegmentedControl
            id="theme"
            aria-labelledby="theme-label"
            value={draft.theme}
            options={THEMES}
            onChange={(t) => void chooseTheme(t)}
          />
        </SettingRow>
        <SettingRow
          stacked
          label="Palette"
          labelId="palette-label"
          help="Hover a palette to preview it across the whole app; click to keep it."
        >
          <PalettePicker
            id="palette"
            aria-labelledby="palette-label"
            value={saved.palette}
            onChoose={(p) => void choosePalette(p)}
            onPreview={previewPalette}
          />
        </SettingRow>
        <SettingRow label="Density" labelId="display-mode-label">
          <SegmentedControl
            id="display-mode"
            aria-labelledby="display-mode-label"
            value={draft.display_mode}
            options={optionsWith(DENSITIES, draft.display_mode)}
            onChange={(v) => void chooseDensity(v)}
          />
        </SettingRow>
        <SettingRow
          label="Reduce motion"
          labelId="reduce-motion-label"
          help="Follows your system setting unless turned on. Doesn't change streaming speed."
        >
          <SegmentedControl
            id="reduce-motion"
            aria-labelledby="reduce-motion-label"
            value={draft.reduce_motion ? "on" : "system"}
            options={REDUCE_MOTION}
            onChange={(v) => void chooseReduceMotion(v === "on")}
          />
        </SettingRow>
        <SettingRow
          label="Reply streaming"
          labelId="stream-speed-label"
          help={
            <>
              {streamSpeedHint(speed, clampWpm(draft.stream_wpm))}
              {speed !== "off" &&
                " A long reply can keep revealing after the agent finishes; Show all skips ahead."}
            </>
          }
        >
          <SegmentedControl
            id="stream-speed"
            aria-labelledby="stream-speed-label"
            value={speed}
            options={STREAM_SPEEDS}
            onChange={(v) => void chooseStreamSpeed(v)}
          />
        </SettingRow>
        {speed === "custom" && (
          <SettingRow nested label="Words per minute" htmlFor="stream-wpm">
            <NumberField
              id="stream-wpm"
              live={false}
              min={MIN_STREAM_WPM}
              max={MAX_STREAM_WPM}
              step={25}
              unit="wpm"
              value={clampWpm(draft.stream_wpm)}
              onChange={(n) => void commitWpm(n)}
            />
          </SettingRow>
        )}
      </SettingsCard>

      <SettingsCard title="Conversation">
        <SettingRow
          label="Export format"
          labelId="export-format-label"
          help="What /export downloads. Ask shows a Markdown or JSON choice until you pick one."
        >
          <SegmentedControl
            id="export-format"
            aria-labelledby="export-format-label"
            value={draft.export_format || "ask"}
            options={EXPORT_FORMATS}
            onChange={(v) => void chooseExportFormat(v)}
          />
        </SettingRow>
      </SettingsCard>

      <SettingsCard title="Notifications">
        <SettingRow
          label="Notifications on this device"
          htmlFor="notifications-enabled"
          help="mads notifies the device you're using when a turn finishes, an approval is needed, a pipeline finishes or a session crashes. Nothing shows for the session you're looking at."
        >
          <Switch
            id="notifications-enabled"
            checked={draft.notifications_enabled !== false}
            onChange={(on) => void saveFields({ notifications_enabled: on })}
          />
        </SettingRow>
      </SettingsCard>
    </div>
  );
}
