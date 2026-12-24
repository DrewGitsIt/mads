import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { requestOpenSettings } from "../../../appNavigation";
import { Caret } from "../../../components/Caret/Caret";
import { Popover } from "../../../components/Popover/Popover";
import { useIsRemoteHost } from "../../../router/hostScope";
import { useHiddenModels } from "../../../router/useHiddenModels";
import { useProviderCatalogs } from "../../../router/useProviderModels";
import { modelDisplayName } from "../../../router/modelDisplay";
import { effortSupport } from "../../../router/effort";
import { useProviderInfos } from "../../../router/useProviderInfos";
import { providerLabel } from "../../settings/providerBehaviors";
import type { Model, ModelCatalog, ResolvedSessionField } from "../../../router/types";
import { EffortPane } from "./EffortPane";
import { LockedPill, type PillLock } from "./LockedPill";
import { PillMenu, type PillMenuGroup, type PillMenuItem } from "./PillMenu";
import pillStyles from "./pills.module.css";

// emptyNote explains an empty group. "Couldn't ask the harness" and "the
// harness has nothing" are different problems for the user; the first sends
// them to Settings, which shows the harness's own error in full.
function emptyNote(catalog: ModelCatalog): string {
  switch (catalog.state) {
    case "refreshing":
    case "pending":
      return "discovering models…";
    case "unavailable":
      return "can't list models";
    default:
      return "no models";
  }
}

export interface ModelPillProps {
  provider?: string;
  model?: string;
  resolved?: ResolvedSessionField;
  resolvedProvider?: string;
  onChange: (provider: string, model: Model) => void;
  /** Fixed by context (e.g. a link): renders the read-only LockedPill with the reason as its tooltip. */
  locked?: PillLock;
  /** Overrides the "staged override" accent; default: any value is staged. The /new card passes "differs from this session". */
  modified?: boolean;
  /** The staged reasoning-effort level (native name); absent = the harness default. */
  effort?: string;
  /**
   * Sets or clears (undefined) the staged level. Without it the menu has no
   * effort pane. Also called with undefined when a model pick (or a change
   * in what the pill resolves to) leaves the staged level unsupported.
   */
  onEffortChange?: (effort: string | undefined) => void;
}

export function ModelPill({
  provider,
  model,
  resolved,
  resolvedProvider,
  onChange,
  locked,
  modified,
  effort,
  onEffortChange,
}: ModelPillProps) {
  const [open, setOpen] = useState(false);
  const catalogs = useProviderCatalogs();
  const infos = useProviderInfos();
  const hidden = useHiddenModels(open);
  const remote = useIsRemoteHost();

  const models = catalogs[provider ?? ""]?.models ?? [];

  // What the session would start with: the staged pick, else what an
  // unstaged pill resolves to. Effort belongs to that model.
  const current = provider ?? resolvedProvider;
  const currentModel = model ?? (provider === undefined || provider === resolvedProvider ? resolved?.value : undefined);
  const currentModels = catalogs[current ?? ""]?.models ?? [];
  const support = effortSupport(infos, currentModels, current, currentModel);
  // A pill no caller stages effort through (no onEffortChange, no level)
  // reads and opens as it did before effort existed.
  const showsEffort =
    support.supported && support.efforts.length > 0 && (onEffortChange !== undefined || effort !== undefined);
  const currentName = currentModel ? (modelDisplayName(currentModel, currentModels) ?? currentModel) : undefined;

  // A staged level the model no longer takes — the resolved default moved
  // under an unstaged pill — goes back to the harness default. Only once
  // the catalog knows the model, never on a still-loading empty answer.
  const knownModel = currentModels.some((m) => m.id === currentModel) && infos.length > 0;
  const stale = Boolean(effort) && knownModel && !support.efforts.some((e) => e.id === effort);
  useEffect(() => {
    if (stale) onEffortChange?.(undefined);
  }, [stale, onEffortChange]);

  let label: string;
  if (model) {
    label = `${modelDisplayName(model, models) ?? model} · ${provider}`;
  } else if (resolved?.value) {
    const resolvedModels = catalogs[resolvedProvider ?? ""]?.models ?? [];
    label = `${modelDisplayName(resolved.value, resolvedModels) ?? resolved.value} · ${resolvedProvider} (default)`;
  } else {
    label = "Select model";
  }
  // The effort suffix: the staged level, else the harness default dimmed;
  // nothing where the provider or model has no levels.
  const effortText = showsEffort ? (effort ?? support.defaultEffort ?? "default") : undefined;
  const effortUnset = showsEffort && !effort;

  // The two-pane menu is wider than the pill row leaves room for near the
  // window's right edge: shift it left until it fits (never past the left).
  const menuRef = useRef<HTMLDivElement>(null);
  const [shift, setShift] = useState(0);
  useLayoutEffect(() => {
    const pop = open ? menuRef.current?.parentElement : undefined;
    if (!pop) return;
    const rect = pop.getBoundingClientRect();
    const naturalLeft = rect.left - shift;
    const over = naturalLeft + rect.width - (window.innerWidth - 8);
    const next = over > 0 ? -Math.max(0, Math.min(over, naturalLeft - 8)) : 0;
    if (next !== shift) setShift(next);
  }, [open, showsEffort, shift]);

  if (locked) {
    return <LockedPill name="model" label={effortText ? `${label} · ${effortText}` : label} lock={locked} />;
  }

  // What the session would start with stays listed whatever is hidden or
  // uninstalled: otherwise the menu couldn't show its own current choice.
  const hiddenProviders = new Set(hidden.hidden_providers ?? []);
  const notShown: string[] = [];
  let hiddenModelCount = 0;
  const groups: PillMenuGroup[] = [];
  const items: PillMenuItem[] = [];
  for (const [providerName, catalog] of Object.entries(catalogs)) {
    const name = providerLabel(providerName);
    if (providerName !== current) {
      if (!catalog.installed) {
        notShown.push(`${name} (not installed)`);
        continue;
      }
      if (hiddenProviders.has(providerName)) {
        notShown.push(name);
        continue;
      }
    }
    const hiddenHere = new Set(hidden.hidden_models?.[providerName] ?? []);
    const shownModels = catalog.models.filter(
      (m) => !hiddenHere.has(m.id) || (providerName === current && m.id === currentModel),
    );
    hiddenModelCount += catalog.models.length - shownModels.length;
    groups.push({
      key: providerName,
      label: name,
      note:
        catalog.models.length === 0 ? (
          // An empty list means three different things and the old
          // menu collapsed all of them into a blank group.
          <div className={pillStyles.groupNote}>
            {emptyNote(catalog)}
            {catalog.state === "unavailable" && !remote && (
              <>
                {" · "}
                <SettingsLink>Settings ›</SettingsLink>
              </>
            )}
          </div>
        ) : undefined,
    });
    for (const m of shownModels) {
      items.push({
        key: `${providerName}/${m.id}`,
        label: m.name,
        group: providerName,
        keywords: [m.id, name, providerName],
        selected: m.id === model && providerName === provider,
        onPick: () => {
          onChange(providerName, m);
          // A level the new model doesn't take goes back to the default;
          // one it does take stays.
          if (
            effort &&
            !effortSupport(infos, catalog.models, providerName, m.id).efforts.some((e) => e.id === effort)
          ) {
            onEffortChange?.(undefined);
          }
          setOpen(false);
        },
      });
    }
  }
  if (hiddenModelCount > 0) notShown.push(`${hiddenModelCount} hidden model${hiddenModelCount === 1 ? "" : "s"}`);

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      style={shift ? { left: shift } : undefined}
      anchor={
        <button
          type="button"
          className={[
            pillStyles.trigger,
            (modified ?? (provider !== undefined || Boolean(model) || Boolean(effort))) ? pillStyles.modified : "",
          ]
            .filter(Boolean)
            .join(" ")}
          onClick={() => setOpen((o) => !o)}
        >
          <span className={pillStyles.key}>model</span> {label}
          {effortText && (
            <>
              {" · "}
              <span className={effortUnset ? pillStyles.effortUnset : undefined} data-testid="model-pill-effort">
                {effortText}
              </span>
            </>
          )}
          <Caret />
        </button>
      }
    >
      <div ref={menuRef}>
        <PillMenu
          placeholder="Search models"
          items={items}
          groups={groups}
          aside={
            showsEffort && onEffortChange ? (
              <EffortPane
                modelName={currentName ?? ""}
                efforts={support.efforts}
                defaultEffort={support.defaultEffort}
                effort={effort}
                onPick={(next) => {
                  // Picks close the menu, as a model pick does; the model stays.
                  onEffortChange(next);
                  setOpen(false);
                }}
              />
            ) : undefined
          }
          // Another device's providers are set in its own Settings, which
          // this device can't open.
          footer={
            !remote && (
              <div className={pillStyles.menuFooter} data-testid="model-menu-footer">
                <SettingsLink>Choose which providers and models appear · Settings › Agents &amp; models</SettingsLink>
                {notShown.length > 0 && <span>Not shown: {notShown.join(", ")}.</span>}
              </div>
            )
          }
        />
      </div>
    </Popover>
  );
}

/** Opens Settings at Agents & models, where the Providers card is. */
function SettingsLink({ children }: { children: ReactNode }) {
  return (
    <button type="button" className={pillStyles.settingsLink} onClick={() => requestOpenSettings("models")}>
      {children}
    </button>
  );
}
