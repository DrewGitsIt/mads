import { Fragment, useState, type KeyboardEvent, type MouseEvent } from "react";
import { Button } from "../../../../components/Button/Button";
import { Caret } from "../../../../components/Caret/Caret";
import { KindIcon } from "../../../../components/KindIcon/KindIcon";
import { SettingTag } from "../../SettingRow";
import { Switch } from "../../../../components/Switch/Switch";
import { Tooltip } from "../../../../components/Tooltip/Tooltip";
import { VerbPicker, type VerbOption } from "../../../../components/VerbPicker/VerbPicker";
import { SettingsCard } from "../../SettingsCard";
import { LEVELS, type DeviceRow, type Level, type PeerCeilings, type SelfMesh, type UpdateBehind } from "../../../../router/devices";
import { rowProblem } from "./network";
import { DeviceDetails } from "./DeviceDetails";
import { hostsSessions, isViewed, kindOfRow, LEVEL_DESC, letsCell, levelOf, needsRepair, platformLabel, showSessionsWhy, statusCell, updateBadge, updateOffer, VERB, versionNote } from "./model";
import styles from "./PairedDevices.module.css";

/** The row's verb options: every level, administer marked "Set here only". */
export function verbOptions(): VerbOption<Level>[] {
  return LEVELS.map((l) => ({
    value: l,
    label: VERB[l],
    description: LEVEL_DESC[l],
    tag: l === "admin" ? <SettingTag tone="muted">Set here only</SettingTag> : undefined,
  }));
}

export interface DeviceTableProps {
  rows: DeviceRow[];
  /** "pop-os": this device's short name, for "this pop-os". */
  host: string;
  openId: string | null;
  onToggle: (id: string | null) => void;
  onLevel: (row: DeviceRow, level: Level) => void;
  onCeilings: (row: DeviceRow, ceilings: PeerCeilings) => void;
  onShowSessions: (row: DeviceRow, show: boolean) => void;
  onRemove: (row: DeviceRow) => void;
  /** Re-pair a viewed row its device no longer has paired (F6 R4). */
  onRepair?: (row: DeviceRow) => void;
  /** Rows with a write in flight. */
  busy: ReadonlySet<string>;
  /** This device's mesh network, for Troubleshoot connection. */
  mesh?: SelfMesh;
  /** Paste a pairing code… from a row's Troubleshoot connection. */
  onPaste?: () => void;
  onToast?: (t: { tone: "ok" | "info" | "bad"; title: string; description?: string }) => void;
  /** Which versions are older than the newest release this device knows of (R5). */
  behind?: UpdateBehind;
}

// Clicks on a row's own controls don't toggle it.
const INTERACTIVE = "button, [role=switch], [role=listbox], [role=option], a, input, [data-tip-anchor]";

/**
 * One table, both directions per row (docs/mockups/paired-devices-v3.html
 * layout C): what the device may do here (editable), what it lets this
 * device do there (read-only), whether its sessions show here, and a status
 * worded by direction. A row opens its details inline beneath it, one at a
 * time; Esc or a second click closes them.
 */
export function DeviceTable({ rows, host, openId, onToggle, onLevel, onCeilings, onShowSessions, onRemove, onRepair, busy, mesh, onPaste, onToast, behind }: DeviceTableProps) {
  const now = new Date();
  // The row whose Update action the badge was clicked to reach: its details focus it as they open.
  const [reachUpdate, setReachUpdate] = useState<string | null>(null);
  return (
    <SettingsCard className={styles.wrap}>
      <table className={styles.table}>
        <thead>
          <tr>
            <th>Device</th>
            <th>On this {host}, it may</th>
            <th className={styles.letsCol}>It lets this {host}</th>
            <th>Show sessions</th>
            <th>Status</th>
            <th>
              <span className={styles.srOnly}>Details</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => {
            const open = openId === row.id;
            const toggle = () => onToggle(open ? null : row.id);
            const lets = letsCell(row, host, now);
            const offer = updateOffer(row.mads_version, behind);
            const version = versionNote(row, host, offer);
            const update = updateBadge(offer, row.name);
            const status = statusCell(row, host, now);
            const why = showSessionsWhy(row, host);
            const viewed = isViewed(row);
            const kind = kindOfRow(row);
            const rowBusy = busy.has(row.id);
            const sw = (
              <Switch
                checked={viewed}
                onChange={(v) => onShowSessions(row, v)}
                aria-label={`Show mads sessions from ${row.name}`}
                disabled={rowBusy || (!!why && !viewed)}
              />
            );
            return (
              <Fragment key={row.id}>
                <tr
                  className={styles.row}
                  tabIndex={0}
                  aria-expanded={open}
                  aria-controls={open ? `detail-${row.id}` : undefined}
                  data-device={row.name}
                  data-problem={(hostsSessions(row) && rowProblem(row)) || undefined}
                  onClick={(e: MouseEvent) => {
                    const target = e.target as HTMLElement;
                    if (target.closest(INTERACTIVE)) return;
                    // The update badge opens the row like any other part of it, then takes you to the Update action.
                    setReachUpdate(!open && target.closest("[data-update-available]") ? row.id : null);
                    toggle();
                  }}
                  onKeyDown={(e: KeyboardEvent<HTMLTableRowElement>) => {
                    if (e.target !== e.currentTarget) return;
                    if (e.key === "Enter" || e.key === " ") {
                      e.preventDefault();
                      toggle();
                    } else if (e.key === "Escape" && open) {
                      e.preventDefault();
                      onToggle(null);
                    }
                  }}
                >
                  <td>
                    <span className={styles.name}>
                      <KindIcon kind={kind} label={platformLabel(row.remote?.platform)} />
                      <span className={styles.nameText}>{row.name}</span>
                      {/* Tags are not controls: a click on one is a click on the row. */}
                      {version && (
                        <Tooltip tip={version.tip}>
                          <span className={styles.versionTag} data-tone={version.tone} data-version-tag="">
                            {version.text}
                          </span>
                        </Tooltip>
                      )}
                      {update && (
                        <Tooltip tip={update.tip}>
                          <span className={styles.versionTag} data-tone={update.tone} data-update-available="">
                            {update.text}
                          </span>
                        </Tooltip>
                      )}
                    </span>
                  </td>
                  <td>
                    {row.fingerprint ? (
                      <VerbPicker<Level>
                        value={levelOf(row)}
                        options={verbOptions()}
                        onChange={(l) => onLevel(row, l)}
                        aria-label={`What ${row.name} may do with mads on this ${host}`}
                        disabled={rowBusy}
                      />
                    ) : (
                      <span className={styles.notPaired}>Not paired</span>
                    )}
                  </td>
                  <td className={styles.letsCol}>
                    <span data-tip-anchor="">
                      <Tooltip tip={lets.tip}>
                        <span className={styles.lets} data-level={lets.level} data-stale={lets.stale || undefined} data-lets="">
                          {lets.text}
                        </span>
                      </Tooltip>
                    </span>
                  </td>
                  <td>
                    {why && !viewed ? (
                      <span data-tip-anchor="">
                        <Tooltip tip={why} className={styles.switchCell}>
                          {sw}
                        </Tooltip>
                      </span>
                    ) : (
                      sw
                    )}
                  </td>
                  <td>
                    <span data-tip-anchor="">
                      <Tooltip tip={status.tip} align="end">
                        <span className={styles.status} data-status="">
                          <span className={styles.dot} data-dot={status.dot} aria-hidden="true" />
                          <span className={styles.statusText}>{status.text}</span>
                        </span>
                      </Tooltip>
                    </span>
                    {onRepair && needsRepair(row) && (
                      <Button variant="primary" size="sm" className={styles.repair} disabled={rowBusy} onClick={() => onRepair(row)} aria-label={`Re-pair ${row.name}`}>
                        Re-pair
                      </Button>
                    )}
                  </td>
                  <td className={styles.chev}>
                    <Caret className={styles.chevCaret} />
                  </td>
                </tr>
                {open && (
                  <tr className={styles.detailRow}>
                    <td colSpan={6}>
                      <DeviceDetails
                        row={row}
                        rows={rows}
                        onCeilings={(c) => onCeilings(row, c)}
                        onRemove={() => onRemove(row)}
                        busy={rowBusy}
                        mesh={mesh}
                        host={host}
                        offer={offer}
                        focusUpdate={reachUpdate === row.id}
                        onFocusedUpdate={() => setReachUpdate(null)}
                        onPaste={onPaste}
                        onToast={onToast}
                      />
                    </td>
                  </tr>
                )}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </SettingsCard>
  );
}
