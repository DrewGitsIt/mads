import { useEffect, useState } from "react";
import { Switch } from "../../../components/Switch/Switch";
import { router } from "../../../router/client";
import type { Config, Workspace } from "../../../router/types";
import { useProviderCatalogs, type ProviderCatalog } from "../../../router/useProviderModels";
import { providerLabel } from "../providerBehaviors";
import { SettingRow, SettingTag, type SettingTagTone } from "../SettingRow";
import { SettingsCard } from "../SettingsCard";
import styles from "./ProvidersCard.module.css";

/** Past this many chips the list gets a filter field. */
const CHIP_FILTER_THRESHOLD = 15;

function status(catalog: ProviderCatalog): { tone: SettingTagTone; tag: string; detail?: string } {
  if (!catalog.installed) return { tone: "muted", tag: "not installed", detail: catalog.notInstalledDetail };
  switch (catalog.state) {
    case "pending":
    case "refreshing":
      return { tone: "info", tag: "discovering" };
    case "unavailable":
      return { tone: "bad", tag: "can't list models", detail: catalog.detail };
    default:
      return { tone: "ok", tag: "ready" };
  }
}

/**
 * What each provider's models are a default for, by model id ("" for the
 * provider itself): the global defaults and every workspace's. Hiding one
 * doesn't stop it starting sessions — the chip says so.
 */
function defaultUses(provider: string, draft: Config, workspaces: Workspace[]): Map<string, string[]> {
  const uses = new Map<string, string[]>();
  const add = (model: string, who: string) => uses.set(model, [...(uses.get(model) ?? []), who]);
  if (draft.default_provider === provider) {
    add("", "your default provider");
    if (draft.default_model) add(draft.default_model, "your default model");
  }
  for (const ws of workspaces) {
    const wsProvider = ws.defaults.provider || draft.default_provider;
    if (wsProvider !== provider) continue;
    if (ws.defaults.provider) add("", `workspace ${ws.name}`);
    if (ws.defaults.model) add(ws.defaults.model, `workspace ${ws.name}`);
  }
  return uses;
}

function usedByNote(uses: string[] | undefined): string | undefined {
  if (!uses?.length) return undefined;
  return `Used as the default by ${uses.join(", ")}. Hiding it keeps those working; the picker still shows it when a session would start with it.`;
}

export interface ProvidersCardProps {
  draft: Config;
  setDraft: (draft: Config) => void;
}

/**
 * Settings › Agents & models › Providers: which providers and models the
 * Launchpad's model picker shows. A switch per provider, and its "N models"
 * opens the models under it as chips that toggle. Saved as what's hidden
 * (hidden_providers, hidden_models), so a provider installed or a model
 * pulled later shows up on its own. A provider that isn't installed is
 * listed, dimmed, with the reason: the picker leaves it out regardless.
 */
export function ProvidersCard({ draft, setDraft }: ProvidersCardProps) {
  const catalogs = useProviderCatalogs();
  const [workspaces, setWorkspaces] = useState<Workspace[]>([]);
  const [expanded, setExpanded] = useState<string>();
  const [filter, setFilter] = useState("");

  useEffect(() => {
    router
      .listWorkspaces()
      .then(setWorkspaces)
      .catch(() => setWorkspaces([]));
  }, []);

  const hiddenProviders = draft.hidden_providers ?? [];
  const hiddenModels = draft.hidden_models ?? {};

  function setProviderShown(provider: string, shown: boolean) {
    const rest = hiddenProviders.filter((p) => p !== provider);
    setDraft({ ...draft, hidden_providers: shown ? rest : [...rest, provider] });
  }

  function setModelsHidden(provider: string, ids: string[]) {
    const next = { ...hiddenModels };
    if (ids.length) next[provider] = ids;
    else delete next[provider];
    setDraft({ ...draft, hidden_models: next });
  }

  return (
    <SettingsCard title="Providers" className={styles.card} id="providers-card">
      <div className={styles.lede}>
        What appears in the Launchpad’s model picker. Models a provider adds later show up automatically.
      </div>
      {Object.entries(catalogs).map(([name, catalog]) => {
        const label = providerLabel(name);
        const st = status(catalog);
        const shown = !hiddenProviders.includes(name);
        const hiddenHere = hiddenModels[name] ?? [];
        const total = catalog.models.length;
        const visible = catalog.models.filter((m) => !hiddenHere.includes(m.id)).length;
        const uses = defaultUses(name, draft, workspaces);
        const open = expanded === name && total > 0;
        const q = filter.trim().toLowerCase();
        const chips = open && q ? catalog.models.filter((m) => `${m.name} ${m.id}`.toLowerCase().includes(q)) : catalog.models;
        const switchId = `provider-shown-${name}`;

        return (
          <div key={name} className={styles.provider} data-provider={name}>
            <SettingRow
              label={label}
              htmlFor={catalog.installed ? switchId : undefined}
              tag={<SettingTag tone={st.tone}>{st.tag}</SettingTag>}
              disabled={!catalog.installed}
              help={
                <>
                  {st.detail && <span className={styles.detail}>{st.detail}</span>}
                  {catalog.installed && total > 0 && (
                    <button
                      type="button"
                      className={styles.count}
                      aria-expanded={open}
                      onClick={() => {
                        setExpanded(open ? undefined : name);
                        setFilter("");
                      }}
                    >
                      {visible === total ? `${total} model${total === 1 ? "" : "s"}` : `${visible} of ${total} models`}{" "}
                      {open ? "▴" : "▾"}
                    </button>
                  )}
                  {!shown && uses.get("") && <span className={styles.detail}>{usedByNote(uses.get(""))}</span>}
                </>
              }
            >
              {catalog.installed && (
                <Switch
                  id={switchId}
                  checked={shown}
                  aria-label={`Show ${label} in the model picker`}
                  title={usedByNote(uses.get(""))}
                  onChange={(on) => setProviderShown(name, on)}
                />
              )}
            </SettingRow>
            {open && (
              <div className={styles.models} data-testid={`provider-models-${name}`}>
                {total > CHIP_FILTER_THRESHOLD && (
                  <input
                    type="search"
                    className={styles.filter}
                    aria-label={`Filter ${label} models`}
                    placeholder="Filter"
                    value={filter}
                    onChange={(e) => setFilter(e.target.value)}
                  />
                )}
                <div className={styles.chips}>
                  {chips.map((m) => {
                    const isHidden = hiddenHere.includes(m.id);
                    const note = usedByNote(uses.get(m.id));
                    return (
                      <button
                        key={m.id}
                        type="button"
                        aria-pressed={!isHidden}
                        className={[styles.chip, isHidden ? styles.chipHidden : ""].filter(Boolean).join(" ")}
                        title={[m.id !== m.name ? m.id : "", note].filter(Boolean).join("\n") || undefined}
                        onClick={() =>
                          setModelsHidden(name, isHidden ? hiddenHere.filter((id) => id !== m.id) : [...hiddenHere, m.id])
                        }
                      >
                        {m.name}
                        {note && <span aria-label="used as a default"> ★</span>}
                      </button>
                    );
                  })}
                </div>
                <div className={styles.chipHint}>
                  Click a model to hide or show it
                  {hiddenHere.length > 0 && (
                    <>
                      {" · "}
                      <button type="button" className={styles.count} onClick={() => setModelsHidden(name, [])}>
                        Show all
                      </button>
                    </>
                  )}
                </div>
              </div>
            )}
          </div>
        );
      })}
    </SettingsCard>
  );
}
