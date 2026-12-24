import { useEffect, useMemo, useState } from "react";
import { Button } from "../../../components/Button/Button";
import { ConfirmDialog } from "../../../components/ConfirmDialog/ConfirmDialog";
import { router } from "../../../router/client";
import { getAllEvents } from "../../../router/eventPages";
import type { Harness, HarnessCopy, HarnessUpdateJob, Session } from "../../../router/types";
import { SettingRow, SettingTag, type SettingTagTone } from "../SettingRow";
import { SettingsCard } from "../SettingsCard";
import { StatusLine } from "../StatusLine";
import { useHarnesses } from "../state/useHarnesses";
import { compareVersions, newestFor, REMOVES_OLD_NOTE, SELF, updatePlan } from "./harnesses/allDevices";
import { AllDevicesGrid } from "./harnesses/AllDevicesGrid";
import { remoteUpdates } from "./harnesses/remoteUpdatedBy";
import { apiFor, useAllDevices } from "./harnesses/useAllDevices";
import styles from "./HarnessesCard.module.css";

// Readable names for install channels and reported-copy roles
// (pkg/harnesscatalog). An unknown one shows as it is.
const CHANNEL_LABELS: Record<string, string> = {
  "claude-native": "native installer",
  "claude-local-legacy": "legacy local install",
  "codex-standalone": "standalone installer",
  "codex-daemon": "codex app-server daemon",
  "chatgpt-app": "ChatGPT app",
  "goose-desktop": "Goose Desktop",
  "goose-installer": "goose installer",
  "kiro-app": "Kiro app",
  "kiro-installer": "Kiro installer",
  "hermes-installer": "Hermes installer",
  "agy-installer": "Antigravity installer",
  homebrew: "Homebrew",
  "homebrew-cask": "Homebrew",
  npm: "npm",
};

const ROLE_LABELS: Record<string, string> = {
  "claude-desktop": "Claude Desktop’s own copy (separate sign-in)",
  "codex-daemon": "the codex daemon’s private copy",
  "vscode-extension": "VS Code extension",
};

function copyOrigin(c: HarnessCopy): string {
  if (c.desktop_app) return "desktop app, not the CLI";
  if (c.role) return ROLE_LABELS[c.role] ?? c.role;
  return c.channel ? (CHANNEL_LABELS[c.channel] ?? c.channel) : "";
}

/** The All devices chip's key. */
const ALL = "all";

/** What a finished update job reads as; newest is what this copy's update should have installed. */
function jobResult(job: HarnessUpdateJob, newest?: string): { tone: "ok" | "bad" | "warn" | "muted"; text: string } {
  if (job.state === "failed") return { tone: "bad", text: `Update failed${job.error ? `: ${job.error}` : ""}` };
  if (job.to_version && job.to_version !== job.from_version)
    return { tone: "ok", text: `Updated to v${job.to_version}` };
  const at = job.to_version ?? job.from_version;
  if (at && newest && compareVersions(newest, at) > 0)
    return { tone: "warn", text: `The update command ran but didn’t install v${newest}: still v${at}` };
  return { tone: "muted", text: `The update ran; still v${job.to_version ?? job.from_version ?? "?"}` };
}

function chosenCopy(h: Harness): HarnessCopy | undefined {
  return h.copies.find((c) => c.chosen);
}

/** Copies the user could pin: CLIs mads can run that aren't the one it runs. */
function pinnable(c: HarnessCopy): boolean {
  return !c.desktop_app && !c.unusable && !c.chosen;
}

function signIn(h: Harness): { tone: SettingTagTone; text: string } | undefined {
  const markers = h.auth ?? [];
  if (markers.some((a) => a.found && a.means === "signed_in")) return { tone: "ok", text: "signed in" };
  if (markers.some((a) => a.found)) return { tone: "ok", text: "configured" };
  if (markers.length && chosenCopy(h)) return { tone: "muted", text: "not signed in" };
  return undefined;
}

function status(h: Harness): { tone: SettingTagTone; text: string } {
  const c = chosenCopy(h);
  if (!c) {
    if (h.copies.some((x) => x.desktop_app)) return { tone: "warn", text: "desktop app only" };
    return { tone: "muted", text: "not installed" };
  }
  if (c.unusable) return { tone: "bad", text: "not usable" };
  return { tone: "ok", text: c.version ? `v${c.version}` : "installed" };
}

/**
 * Settings › Agents & models › Installed agents (docs/HARNESS-DETECTION-DESIGN.md D4):
 * the agent CLIs on this device and which copy mads runs. When there are several
 * copies, "N copies" opens them with a "Use this copy" per runnable one, a pin kept
 * on this device. Below, agents found that mads can't drive yet.
 */
export interface DeviceHarnessesProps {
  /** The device shown: "self", or a paired device's name. */
  device?: string;
  /** What that device lets this one do: control reads only. */
  readOnly?: boolean;
}

/** One device's agents: this device's, or a paired device's through /peers/<device>. */
export function DeviceHarnesses({ device = SELF, readOnly = false }: DeviceHarnessesProps) {
  const api = useMemo(() => apiFor(device), [device]);
  const { inventory, loading, busy, error, latest, updates, rescan, pin, clearPin, update } = useHarnesses(api);
  const where = device === SELF ? "this device" : device;
  // On this device: which paired device updated an agent here (its
  // harness.update_done milestone), named on the row while that version runs.
  const [updatedBy, setUpdatedBy] = useState<Map<string, { by: string; to?: string }>>(new Map());
  useEffect(() => {
    if (device !== SELF) return;
    let live = true;
    getAllEvents(router, { sessionId: "", types: ["harness.update_done"] })
      .then((evs) => live && setUpdatedBy(remoteUpdates(evs)))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [device, inventory]);
  const [expanded, setExpanded] = useState<string>();
  // The update awaiting confirmation, with how many running sessions use it.
  const [confirming, setConfirming] = useState<{ h: Harness; version: string; sessions?: number }>();

  function askUpdate(h: Harness, version: string) {
    setConfirming({ h, version });
    router
      .listSessions({ scope: "all" })
      .then((all) => {
        const onDevice = (s: Session) => (device === SELF ? (s.host?.self ?? true) : s.host?.name === device);
        const n = all.filter((s) => s.provider === h.adapter && s.activity === "active" && onDevice(s)).length;
        setConfirming((c) => (c && c.h.id === h.id ? { ...c, sessions: n } : c));
      })
      .catch(() => {});
  }

  // Defensive about shape: an older Router, or none, answers something else.
  const harnesses = (Array.isArray(inventory?.harnesses) ? inventory.harnesses : []).map((h) => ({
    ...h,
    copies: h.copies ?? [],
  }));
  const adapters = harnesses.filter((h) => h.adapter);
  const detected = harnesses.filter((h) => !h.adapter && h.copies.length > 0);

  return (
    <>
      <div className={styles.lede}>
        <span>
          {`The agent CLIs mads found on ${where}, and the copy it runs: the one ${device === SELF ? "your" : "its"} terminal runs, unless you choose another.`}
          {readOnly && ` ${device} lets this device view its agents, not change them.`}
        </span>
        <Button size="sm" variant="ghost" onClick={rescan} disabled={loading || busy} data-testid="harnesses-rescan">
          {busy ? "Scanning…" : "Rescan"}
        </Button>
      </div>
      {loading && <div className={styles.lede}>Looking for agents…</div>}
      {adapters.map((h) => {
        const st = status(h);
        const si = signIn(h);
        const chosen = chosenCopy(h);
        const others = h.copies.filter((c) => !c.chosen);
        const open = expanded === h.id;
        const job = updates[h.id];
        const running = job?.state === "running";
        const newest = newestFor(h, latest);
        const behind = !!newest && !!chosen?.version && compareVersions(newest, chosen.version) > 0;
        const canUpdate = !readOnly && behind && !!h.update?.argv?.length && !running;
        const result = job && !running ? jobResult(job, newest) : undefined;
        return (
          <div key={h.id} className={styles.harness} data-harness={h.id}>
            {/* Stacked: the row rarely has a control ("Use default" only when
                pinned), and a reserved control column squeezes the paths to
                nothing in narrow places like the first-run wizard. */}
            <SettingRow
              stacked
              label={h.display_name}
              tag={
                <>
                  <SettingTag tone={st.tone}>{st.text}</SettingTag>
                  {si && <SettingTag tone={si.tone}>{si.text}</SettingTag>}
                  {h.chosen_by === "pin" && <SettingTag tone="info">chosen</SettingTag>}
                  {updatedBy.get(h.id)?.to === chosen?.version && updatedBy.get(h.id) && (
                    <SettingTag tone="info">{`updated by ${updatedBy.get(h.id)!.by}`}</SettingTag>
                  )}
                  {running ? (
                    <SettingTag tone="info">updating…</SettingTag>
                  ) : (
                    behind && <SettingTag tone="warn">{`v${newest} available`}</SettingTag>
                  )}
                </>
              }
              disabled={!chosen}
              help={
                <>
                  {chosen && (
                    <span className={styles.path} data-testid={`harness-chosen-${h.id}`}>
                      {chosen.path}
                      {copyOrigin(chosen) && <span className={styles.origin}> · {copyOrigin(chosen)}</span>}
                    </span>
                  )}
                  {chosen?.unusable && <span className={styles.detail}>{chosen.unusable}</span>}
                  {behind && !running && h.update?.manual && (
                    <span className={styles.detail} data-testid={`harness-update-note-${h.id}`}>
                      {h.update.manual}
                    </span>
                  )}
                  {job && result && (
                    <span className={styles[`job_${result.tone}`]} data-testid={`harness-update-result-${h.id}`}>
                      {result.text}
                      {result.tone !== "ok" && job.output && (
                        <details className={styles.output}>
                          <summary>Output</summary>
                          <pre>{job.output}</pre>
                        </details>
                      )}
                    </span>
                  )}
                  {(h.notices ?? []).map((n) => (
                    <span key={n.code} className={styles.notice} data-notice={n.code}>
                      {n.text}
                    </span>
                  ))}
                  {others.length > 0 && (
                    <button
                      type="button"
                      className={styles.link}
                      aria-expanded={open}
                      onClick={() => setExpanded(open ? undefined : h.id)}
                    >
                      {h.copies.length} copies {open ? "▴" : "▾"}
                    </button>
                  )}
                </>
              }
            >
              {(h.chosen_by === "pin" || canUpdate) && (
                <div className={styles.actions}>
                  {canUpdate && newest && (
                    <Button size="sm" variant="primary" disabled={busy} onClick={() => askUpdate(h, newest)}>
                      {`Update to v${newest}`}
                    </Button>
                  )}
                  {h.chosen_by === "pin" && (
                    <Button size="sm" variant="secondary" disabled={busy} onClick={() => clearPin(h.id)}>
                      Use default
                    </Button>
                  )}
                </div>
              )}
            </SettingRow>
            {open && (
              <ul className={styles.copies} data-testid={`harness-copies-${h.id}`}>
                {h.copies.map((c) => (
                  <li key={c.path} className={styles.copy} data-copy={c.path}>
                    <div className={styles.copyText}>
                      <span className={styles.path}>{c.path}</span>
                      <span className={styles.origin}>
                        {[c.version ? `v${c.version}` : c.desktop_app ? "" : (c.version_error ?? ""), copyOrigin(c)]
                          .filter(Boolean)
                          .join(" · ")}
                      </span>
                    </div>
                    {c.chosen ? (
                      <SettingTag tone="ok">in use</SettingTag>
                    ) : !readOnly && pinnable(c) ? (
                      <Button size="sm" variant="secondary" disabled={busy} onClick={() => pin(h.id, c.path)}>
                        Use this copy
                      </Button>
                    ) : null}
                  </li>
                ))}
              </ul>
            )}
          </div>
        );
      })}
      {detected.length > 0 && (
        <div className={styles.detected} data-testid="harnesses-detected">
          <div className={styles.detectedTitle}>{`Also on ${where}`}</div>
          <ul>
            {detected.map((h) => {
              const c = chosenCopy(h) ?? h.copies[0];
              return (
                <li key={h.id} data-harness={h.id}>
                  <span className={styles.detectedName}>{h.display_name}</span>
                  {c?.version && <span className={styles.origin}> v{c.version}</span>}
                  <span className={styles.origin}> · mads can’t run this one yet</span>
                </li>
              );
            })}
          </ul>
        </div>
      )}
      <ConfirmDialog
        open={!!confirming}
        title={confirming ? `Update ${confirming.h.display_name} to v${confirming.version}?` : ""}
        confirmLabel="Update"
        confirmTone="primary"
        description={
          confirming && (
            <>
              <span className={styles.confirmLine}>
                {device === SELF ? "mads runs" : `${device} runs`} <code>{confirming.h.update?.argv?.join(" ")}</code>{" "}
                {device === SELF ? "on this device." : "now, and its activity log records that this device asked."}
              </span>
              {confirming.sessions !== undefined && confirming.sessions > 0 && (
                <span className={styles.confirmLine}>
                  {confirming.sessions === 1 ? "1 running session uses" : `${confirming.sessions} running sessions use`}{" "}
                  {confirming.h.display_name}: they keep the version they started with until their agent restarts.
                  {confirming.h.update?.removes_old && ` ${REMOVES_OLD_NOTE}`}
                </span>
              )}
            </>
          )
        }
        onConfirm={() => {
          if (confirming) update(confirming.h.id);
          setConfirming(undefined);
        }}
        onCancel={() => setConfirming(undefined)}
      />
      {error && (
        <StatusLine tone="bad" testId="harnesses-error">
          {error}
        </StatusLine>
      )}
    </>
  );
}

/**
 * Settings › Agents & models › Installed agents. With paired devices that host
 * sessions and let this one control or administer them, device chips choose
 * All devices (the default: agents × devices, Update all) or one device's card
 * (docs/mockups/remote-agents-v2.html). With none, it is this device's card.
 */
export function HarnessesCard() {
  const all = useAllDevices();
  const peers = all.devices.filter((d) => d.key !== SELF);
  const [view, setView] = useState<string>(ALL);
  const shown = peers.length === 0 ? SELF : view === ALL || all.devices.some((d) => d.key === view) ? view : ALL;
  const counts = new Map<string, number>();
  for (const p of updatePlan(all.devices, all.invs, all.latest))
    counts.set(p.device.key, (counts.get(p.device.key) ?? 0) + 1);
  const total = [...counts.values()].reduce((a, b) => a + b, 0);
  const chip = (key: string, label: string, n: number, dim = false) => (
    <button
      key={key}
      type="button"
      className={[styles.chip, dim && styles.chipDim].filter(Boolean).join(" ")}
      aria-pressed={shown === key}
      onClick={() => setView(key)}
      data-chip={key}
    >
      {label}
      {n > 0 && !all.running && <span className={styles.chipCount}>{n}</span>}
    </button>
  );
  const device = all.devices.find((d) => d.key === shown);
  return (
    <SettingsCard title="Installed agents" className={styles.card} id="harnesses-card">
      {peers.length > 0 && (
        <div className={styles.chips} role="group" aria-label="Devices">
          {chip(ALL, "All devices", total)}
          {all.devices.map((d) =>
            chip(d.key, d.key === SELF ? "This device" : d.name, counts.get(d.key) ?? 0, !d.online),
          )}
        </div>
      )}
      {shown === ALL ? (
        <AllDevicesGrid all={all} onOpenDevice={setView} />
      ) : (
        <DeviceHarnesses key={shown} device={shown} readOnly={device?.level === "control"} />
      )}
    </SettingsCard>
  );
}
