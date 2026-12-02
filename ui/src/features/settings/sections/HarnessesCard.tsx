import { useState } from "react";
import { Button } from "../../../components/Button/Button";
import { ConfirmDialog } from "../../../components/ConfirmDialog/ConfirmDialog";
import { router } from "../../../router/client";
import type { Harness, HarnessCopy, HarnessUpdateJob } from "../../../router/types";
import { SettingRow, SettingTag, type SettingTagTone } from "../SettingRow";
import { SettingsCard } from "../SettingsCard";
import { StatusLine } from "../StatusLine";
import { useHarnesses } from "../state/useHarnesses";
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

/** Dotted numeric version order (1.10.0 > 1.9.2); anything after "-" or "+" is ignored. */
export function compareVersions(a: string, b: string): number {
  const parts = (v: string) =>
    v
      .split(/[-+]/)[0]
      .split(".")
      .map((n) => Number.parseInt(n, 10) || 0);
  const pa = parts(a);
  const pb = parts(b);
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    const d = (pa[i] ?? 0) - (pb[i] ?? 0);
    if (d !== 0) return d < 0 ? -1 : 1;
  }
  return 0;
}

/** What a finished update job reads as. */
function jobResult(job: HarnessUpdateJob): { tone: "ok" | "bad" | "muted"; text: string } {
  if (job.state === "failed") return { tone: "bad", text: `Update failed${job.error ? `: ${job.error}` : ""}` };
  if (job.to_version && job.to_version !== job.from_version) return { tone: "ok", text: `Updated to v${job.to_version}` };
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
export function HarnessesCard() {
  const { inventory, loading, busy, error, latest, updates, rescan, pin, clearPin, update } = useHarnesses();
  const [expanded, setExpanded] = useState<string>();
  // The update awaiting confirmation, with how many running sessions use it.
  const [confirming, setConfirming] = useState<{ h: Harness; version: string; sessions?: number }>();

  function askUpdate(h: Harness, version: string) {
    setConfirming({ h, version });
    router
      .listSessions()
      .then((all) => {
        const n = all.filter((s) => s.provider === h.adapter && s.activity === "active").length;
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
    <SettingsCard title="Installed agents" className={styles.card} id="harnesses-card">
      <div className={styles.lede}>
        <span>
          The agent CLIs mads found on this device, and the copy it runs: the one your terminal runs, unless you choose
          another.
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
        const newest = latest[h.id]?.version;
        const behind = !!newest && !!chosen?.version && compareVersions(newest, chosen.version) > 0;
        const canUpdate = behind && !!h.update?.argv?.length && !running;
        const result = job && !running ? jobResult(job) : undefined;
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
                      {job.state === "failed" && job.output && (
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
                    ) : pinnable(c) ? (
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
          <div className={styles.detectedTitle}>Also on this device</div>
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
                mads runs <code>{confirming.h.update?.argv?.join(" ")}</code> on this device.
              </span>
              {confirming.sessions !== undefined && confirming.sessions > 0 && (
                <span className={styles.confirmLine}>
                  {confirming.sessions === 1 ? "1 running session uses" : `${confirming.sessions} running sessions use`}{" "}
                  {confirming.h.display_name}: they keep the version they started with until their agent restarts.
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
    </SettingsCard>
  );
}
