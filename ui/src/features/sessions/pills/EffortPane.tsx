import type { KeyboardEvent } from "react";
import { DEFAULT_EFFORT_OPTION, defaultEffortLabel } from "../../../conversation/Composer/commands/effort";
import type { ModelEffort } from "../../../router/types";
import { focusPillMenuList } from "./PillMenu";
import pillStyles from "./pills.module.css";

export interface EffortPaneProps {
  /** The model the levels belong to, as the pane's heading names it. */
  modelName: string;
  /** The model's levels, native names, lowest first (non-empty: the caller hides the pane otherwise). */
  efforts: ModelEffort[];
  defaultEffort?: string;
  /** The staged level; absent = the harness default. */
  effort?: string;
  /** undefined = back to the harness default. */
  onPick: (effort: string | undefined) => void;
}

/**
 * The model pill's right pane: "Default (‹default_effort›)" then the
 * selected model's levels by native name, the current one checked. A
 * radiogroup: ↑/↓ move between rows, Enter/Space picks, ← goes back to the
 * model list (its search field, else its selected row).
 */
export function EffortPane({ modelName, efforts, defaultEffort, effort, onPick }: EffortPaneProps) {
  const rows = [
    { id: DEFAULT_EFFORT_OPTION, label: defaultEffortLabel(defaultEffort), description: undefined, value: undefined },
    ...efforts.map((e) => ({ id: e.id, label: e.id, description: e.description, value: e.id })),
  ];

  function onKeyDown(e: KeyboardEvent<HTMLButtonElement>) {
    if (e.key === "ArrowLeft") {
      e.preventDefault();
      focusPillMenuList(e.currentTarget);
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    e.preventDefault();
    const buttons = [...(e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>("button") ?? [])];
    const at = buttons.indexOf(e.currentTarget);
    const step = e.key === "ArrowDown" ? 1 : -1;
    buttons[(at + step + buttons.length) % buttons.length]?.focus();
  }

  const heading = `Effort · ${modelName}`;
  return (
    <>
      <div className={pillStyles.groupLabel}>{heading}</div>
      <div role="radiogroup" aria-label={heading} className={pillStyles.effortGroup}>
        {rows.map((row) => {
          const checked = row.value === effort;
          return (
            <button
              key={row.id}
              type="button"
              role="radio"
              aria-checked={checked}
              title={row.description}
              className={[pillStyles.option, pillStyles.effortOption, checked ? pillStyles.optionSelected : ""]
                .filter(Boolean)
                .join(" ")}
              onClick={() => onPick(row.value)}
              onKeyDown={onKeyDown}
            >
              <span className={pillStyles.effortCheck} aria-hidden="true">
                {checked ? "✓" : ""}
              </span>
              <span className={pillStyles.optionLabel}>{row.label}</span>
              {row.description && <span className={pillStyles.optionDescriptionLine}>{row.description}</span>}
            </button>
          );
        })}
      </div>
    </>
  );
}
