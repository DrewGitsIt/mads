import { useEffect, useState, type ReactNode } from "react";
import { requestOpenSettings } from "../../../appNavigation";
import { Caret } from "../../../components/Caret/Caret";
import { Popover } from "../../../components/Popover/Popover";
import { useHostClient, useIsRemoteHost } from "../../../router/hostScope";
import { useProviderCatalogs } from "../../../router/useProviderModels";
import { modelDisplayName } from "../../../router/modelDisplay";
import { providerLabel } from "../../settings/providerBehaviors";
import type { Config, Model, ModelCatalog, ResolvedSessionField } from "../../../router/types";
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
}

/**
 * What Settings' Providers card hides on this device. Starting on another
 * device hides nothing: its config isn't reachable over the mesh (and a
 * remote start never asks for it), and guessing would hide the wrong things.
 */
function useHidden(open: boolean): Pick<Config, "hidden_providers" | "hidden_models"> {
  const client = useHostClient();
  const remote = useIsRemoteHost();
  const [hidden, setHidden] = useState<Pick<Config, "hidden_providers" | "hidden_models">>({});
  useEffect(() => {
    if (remote) {
      setHidden({});
      return;
    }
    let cancelled = false;
    // On mount, and again on every open: Settings may have changed it since.
    client
      .getConfig()
      .then((cfg) => {
        if (!cancelled) setHidden({ hidden_providers: cfg.hidden_providers, hidden_models: cfg.hidden_models });
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [client, open, remote]);
  return hidden;
}

export function ModelPill({
  provider,
  model,
  resolved,
  resolvedProvider,
  onChange,
  locked,
  modified,
}: ModelPillProps) {
  const [open, setOpen] = useState(false);
  const catalogs = useProviderCatalogs();
  const hidden = useHidden(open);
  const remote = useIsRemoteHost();

  const models = catalogs[provider ?? ""]?.models ?? [];

  let label: string;
  if (model) {
    label = `${modelDisplayName(model, models) ?? model} · ${provider}`;
  } else if (resolved?.value) {
    const resolvedModels = catalogs[resolvedProvider ?? ""]?.models ?? [];
    label = `${modelDisplayName(resolved.value, resolvedModels) ?? resolved.value} · ${resolvedProvider} (default)`;
  } else {
    label = "Select model";
  }

  if (locked) return <LockedPill name="model" label={label} lock={locked} />;

  // What the session would start with stays listed whatever is hidden or
  // uninstalled: otherwise the menu couldn't show its own current choice.
  const current = provider ?? resolvedProvider;
  const currentModel = model ?? (provider === undefined || provider === resolvedProvider ? resolved?.value : undefined);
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
      anchor={
        <button
          type="button"
          className={[pillStyles.trigger, (modified ?? (provider !== undefined || Boolean(model))) ? pillStyles.modified : ""]
            .filter(Boolean)
            .join(" ")}
          onClick={() => setOpen((o) => !o)}
        >
          <span className={pillStyles.key}>model</span> {label}
          <Caret />
        </button>
      }
    >
      <PillMenu
        placeholder="Search models"
        items={items}
        groups={groups}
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
