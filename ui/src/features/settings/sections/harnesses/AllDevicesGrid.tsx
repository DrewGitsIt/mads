import { useState } from "react";
import { Button } from "../../../../components/Button/Button";
import { ConfirmDialog } from "../../../../components/ConfirmDialog/ConfirmDialog";
import { router } from "../../../../router/client";
import {
  cellOf,
  gridAgents,
  REMOVES_OLD_NOTE,
  planKey,
  runSummary,
  SELF,
  updatePlan,
  type DeviceInventory,
  type GridDevice,
  type PlanItem,
} from "./allDevices";
import type { UseAllDevices } from "./useAllDevices";
import styles from "./AllDevicesGrid.module.css";

function levelLabel(d: GridDevice, di?: DeviceInventory): string {
  if (di?.unsupported) return "its mads doesn't report agents: update it first";
  if (di?.error && !di.inv) return "couldn't read its agents";
  if (!d.online) return "offline";
  if (d.level === "self") return "this device";
  return d.level === "admin" ? "administer" : "control: view only";
}

/** What an update command said, when it didn't update anything. */
function Output({ text }: { text?: string }) {
  if (!text) return null;
  return (
    <details className={styles.output}>
      <summary>Output</summary>
      <pre>{text}</pre>
    </details>
  );
}

export interface AllDevicesGridProps {
  all: UseAllDevices;
  /** Opens one device's card. */
  onOpenDevice: (key: string) => void;
}

/**
 * Agents × devices (docs/mockups/remote-agents-v2.html): each cell the version
 * that device runs, against the newest release this device knows of. "Update
 * N" per agent and "Update all" run only what this device may update, after a
 * confirm listing exactly what runs where.
 */
export function AllDevicesGrid({ all, onOpenDevice }: AllDevicesGridProps) {
  const { devices, invs, latest, jobs, running } = all;
  const agents = gridAgents(devices, invs);
  const [asking, setAsking] = useState<{
    plan: PlanItem[];
    ticked: Set<string>;
    title: string;
    sessions?: Map<string, number>;
  }>();
  const summary = runSummary(jobs);
  const hasRun = Object.keys(jobs).length > 0;

  function ask(harness?: string) {
    const plan = updatePlan(devices, invs, latest, harness);
    if (plan.length === 0) return;
    const devs = new Set(plan.map((p) => p.device.key)).size;
    const title = harness
      ? `Update ${plan[0].name} on ${devs} ${devs === 1 ? "device" : "devices"}?`
      : `Update ${plan.length} ${plan.length === 1 ? "agent" : "agents"} on ${devs} ${devs === 1 ? "device" : "devices"}?`;
    setAsking({ plan, ticked: new Set(plan.map((p) => planKey(p.device.key, p.harness))), title });
    // Running sessions those updates reach: they keep their version until restarted.
    router
      .listSessions({ scope: "all" })
      .then((rows) => {
        const counts = new Map<string, number>();
        for (const p of plan) {
          const n = rows.filter(
            (s) =>
              s.activity === "active" &&
              s.provider === agents.find((a) => a.id === p.harness)?.adapter &&
              (p.device.key === SELF ? (s.host?.self ?? true) : s.host?.name === p.device.name),
          ).length;
          if (n) counts.set(p.device.name, (counts.get(p.device.name) ?? 0) + n);
        }
        setAsking((a) => (a ? { ...a, sessions: counts } : a));
      })
      .catch(() => {});
  }

  const total = updatePlan(devices, invs, latest).length;
  const sessionsLine = (m?: Map<string, number>) => {
    if (!m || m.size === 0) return null;
    const n = [...m.values()].reduce((a, b) => a + b, 0);
    const where = [...m.entries()].map(([d, c]) => `${c} on ${d}`).join(", ");
    return `${n} running ${n === 1 ? "session uses" : "sessions use"} these agents (${where}): they keep their version until their agent restarts.`;
  };

  // A ticked update that deletes its old version, on a device with sessions it reaches.
  const reachesRemoved = (a: NonNullable<typeof asking>) =>
    a.plan.some(
      (p) => p.removesOld && a.ticked.has(planKey(p.device.key, p.harness)) && (a.sessions?.get(p.device.name) ?? 0) > 0,
    );

  return (
    <div className={styles.root} data-testid="harness-grid">
      <div className={styles.head}>
        {hasRun ? (
          <span
            className={styles[summary.failed ? "bad" : summary.running ? "info" : summary.same ? "warn" : "ok"]}
            data-testid="grid-summary"
            role="status"
          >
            {summary.running
              ? `Updating ${summary.running} of ${summary.running + summary.updated + summary.failed + summary.same}…`
              : [
                  summary.updated && `${summary.updated} updated`,
                  summary.same && `${summary.same} not updated`,
                  summary.failed && `${summary.failed} failed`,
                ]
                  .filter(Boolean)
                  .join(" · ")}
          </span>
        ) : (
          <span />
        )}
        <Button
          size="sm"
          variant="primary"
          disabled={total === 0 || running}
          onClick={() => ask()}
          data-testid="update-all"
        >
          {`Update all (${total})`}
        </Button>
      </div>
      <div className={styles.scroll}>
        <table className={styles.grid}>
          <thead>
            <tr>
              <th>Agent</th>
              {devices.map((d) => (
                <th key={d.key}>
                  <button type="button" className={styles.devLink} onClick={() => onOpenDevice(d.key)}>
                    {d.name}
                  </button>
                  <span className={styles.sub}>
                    {levelLabel(d, invs[d.key])}
                    {!d.online && invs[d.key]?.asOf ? ` · as of ${new Date(invs[d.key].asOf!).toLocaleString()}` : ""}
                  </span>
                </th>
              ))}
              <th />
            </tr>
          </thead>
          <tbody>
            {agents.map((a) => {
              const n = updatePlan(devices, invs, latest, a.id).length;
              return (
                <tr key={a.id} data-agent={a.id}>
                  <td>
                    <div className={styles.agent}>{a.name}</div>
                    {latest[a.id]?.version && <div className={styles.sub}>newest {latest[a.id].version}</div>}
                  </td>
                  {devices.map((d) => {
                    const key = planKey(d.key, a.id);
                    const run = jobs[key];
                    const c = cellOf(a.id, d, invs[d.key], latest);
                    let body;
                    if (run && (run.error || run.job?.state === "failed")) {
                      body = (
                        <>
                          <span
                            className={`${styles.cell} ${styles.bad}`}
                          >{`${run.job?.from_version ?? c.version ?? ""} ✗`}</span>
                          <span className={styles.note}>
                            {run.error ?? `update failed: ${run.job?.error ?? ""}`}
                          </span>
                          <Output text={run.job?.output} />
                        </>
                      );
                    } else if (run && (!run.job || run.job.state === "running")) {
                      body = (
                        <>
                          <span
                            className={`${styles.cell} ${styles.info}`}
                          >{`${run.job?.from_version ?? c.version ?? ""} → ${c.to ?? ""}…`}</span>
                          <span className={styles.note}>
                            running {run.job?.argv?.map((x, i) => (i === 0 ? x.split("/").pop() : x)).join(" ")}
                          </span>
                        </>
                      );
                    } else if (run?.job) {
                      const changed = run.job.to_version && run.job.to_version !== run.job.from_version;
                      body = (
                        <>
                          <span
                            className={`${styles.cell} ${changed ? styles.ok : styles.warn}`}
                          >{`${run.job.to_version ?? ""} ${changed ? "✓" : ""}`}</span>
                          <span className={styles.note}>
                            {changed ? "updated just now" : "the update command ran but installed nothing"}
                          </span>
                          {!changed && <Output text={run.job.output} />}
                        </>
                      );
                    } else if (c.kind === "none") {
                      body = <span className={`${styles.cell} ${styles.muted}`}>—</span>;
                    } else {
                      body = (
                        <>
                          <span
                            className={`${styles.cell} ${c.kind === "behind" ? styles.warn : c.kind === "current" ? styles.ok : ""} ${d.online ? "" : styles.dim}`}
                          >
                            {c.version ?? "?"}
                          </span>
                          {c.note && <span className={styles.note}>{c.note}</span>}
                        </>
                      );
                    }
                    return (
                      <td key={d.key} data-cell={key} data-kind={c.kind}>
                        {body}
                      </td>
                    );
                  })}
                  <td className={styles.action}>
                    {n > 0 && (
                      <Button size="sm" variant="secondary" disabled={running} onClick={() => ask(a.id)}>
                        {`Update ${n}`}
                      </Button>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      <div className={styles.foot}>
        Counts include only agents this device may update: behind the newest version its install can get, on a device that lets it
        administer mads there, with an update command for how that copy was installed.
      </div>
      <ConfirmDialog
        open={!!asking}
        title={asking?.title ?? ""}
        confirmLabel={asking ? `Update ${asking.ticked.size}` : "Update"}
        confirmTone="primary"
        confirmDisabled={!asking || asking.ticked.size === 0}
        description={
          asking && (
            <>
              <span className={styles.dlgLine}>
                Each device runs its own update command now. Untick any you want to leave.
              </span>
              <ul className={styles.plan} data-testid="update-plan">
                {asking.plan.map((p) => {
                  const key = planKey(p.device.key, p.harness);
                  return (
                    <li key={key}>
                      <label>
                        <input
                          type="checkbox"
                          checked={asking.ticked.has(key)}
                          onChange={(e) =>
                            setAsking((a) => {
                              if (!a) return a;
                              const t = new Set(a.ticked);
                              if (e.target.checked) t.add(key);
                              else t.delete(key);
                              return { ...a, ticked: t };
                            })
                          }
                        />
                        <span>
                          <b>{p.name}</b> on {p.device.key === SELF ? "this device" : p.device.name}: {p.from} → {p.to}
                          <code className={styles.cmd}>{p.argv.join(" ")}</code>
                        </span>
                      </label>
                    </li>
                  );
                })}
              </ul>
              {sessionsLine(asking.sessions) && (
                <span className={styles.dlgLine}>
                  {sessionsLine(asking.sessions)}
                  {reachesRemoved(asking) && ` ${REMOVES_OLD_NOTE}`}
                </span>
              )}
              <span className={styles.dlgLine}>
                Each other device's activity log records the update as asked by this device.
              </span>
            </>
          )
        }
        onConfirm={() => {
          if (asking) all.run(asking.plan.filter((p) => asking.ticked.has(planKey(p.device.key, p.harness))));
          setAsking(undefined);
        }}
        onCancel={() => setAsking(undefined)}
      />
    </div>
  );
}
