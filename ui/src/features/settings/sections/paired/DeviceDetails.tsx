import type { ReactNode } from "react";
import { useEffect, useRef, useState } from "react";
import { Button } from "../../../../components/Button/Button";
import { ConfirmDialog } from "../../../../components/ConfirmDialog/ConfirmDialog";
import { FingerprintGroups } from "../../../../components/Fingerprint/Fingerprint";
import { SegmentedControl } from "../../../../components/SegmentedControl/SegmentedControl";
import { Select } from "../../../../components/Select/Select";
import { InfoTip } from "../../../../components/Tooltip/Tooltip";
import { SettingsCard } from "../../SettingsCard";
import type { DeviceRow, PeerCeilings, SelfMesh } from "../../../../router/devices";
import { ActivityList } from "./DeviceActivity";
import { dateTime, hostsSessions, levelOf, versionDetail, type UpdateOffer } from "./model";
import { confirmCopy } from "./remoteUpdate";
import { TroubleshootConnection } from "./TroubleshootConnection";
import { useRemoteUpdate } from "./useRemoteUpdate";
import styles from "./PairedDevices.module.css";

export const TRUST_OPTIONS = [
  { value: "", label: "No limit" },
  { value: "auto_review", label: "Auto-review" },
  { value: "limited", label: "Limited" },
  { value: "read_only", label: "Read-only" },
];

function OptRow({ id, label, labelId, tag, help, children, stacked }: { id?: string; label: ReactNode; labelId?: string; tag?: ReactNode; help?: ReactNode; children?: ReactNode; stacked?: boolean }) {
  return (
    <div id={id} className={[styles.optRow, stacked && styles.optStacked].filter(Boolean).join(" ")}>
      <div>
        <div className={styles.optLabelLine}>
          <span className={styles.optLabel} id={labelId}>
            {label}
          </span>
          {tag}
        </div>
        {help && <div className={styles.optHelp}>{help}</div>}
      </div>
      {children && <div className={styles.optControl}>{children}</div>}
    </div>
  );
}

export interface DeviceDetailsProps {
  row: DeviceRow;
  rows: DeviceRow[];
  /** Saves new limits (the level unchanged). */
  onCeilings: (ceilings: PeerCeilings) => void;
  onRemove: () => void;
  busy?: boolean;
  /** This device's mesh network, and this device's short name, for Troubleshoot connection. */
  mesh?: SelfMesh;
  host?: string;
  /** This device's newest known release, when the row's device runs an older one (R5). */
  offer?: UpdateOffer | null;
  /** Paste a pairing code… (updates its addresses). */
  onPaste?: () => void;
  onToast?: (t: { tone: "ok" | "info" | "bad"; title: string; description?: string }) => void;
  /** Opened from the row's "Update available" badge: bring the Update action into view and focus it. */
  focusUpdate?: boolean;
  onFocusedUpdate?: () => void;
}

/**
 * A row's details, inline under it: Troubleshoot connection (for a device
 * this one dials), its limits (Advanced options), its fingerprint and
 * pairing date, Remove device…, and its slice of the activity log.
 */
export function DeviceDetails({ row, rows, onCeilings, onRemove, busy, mesh, host = "device", onPaste, onToast, offer, focusUpdate, onFocusedUpdate }: DeviceDetailsProps) {
  const level = levelOf(row);
  const ceilings = row.grant?.ceilings ?? {};
  const chatOn = level === "chat";
  const controlOn = level === "control" || level === "admin";
  const idp = `adv-${row.id}`;
  const version = versionDetail(row, offer ?? null);
  const remote = useRemoteUpdate(row, offer ?? null);
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!focusUpdate) return;
    // The button when this device can update it; otherwise the row that says what is waiting.
    const target = root.current?.querySelector<HTMLElement>("[data-update-button]") ?? root.current?.querySelector<HTMLElement>(`[id="${idp}-version"]`);
    if (target?.matches("button")) target.focus({ preventScroll: true });
    target?.scrollIntoView?.({ block: "nearest" });
    onFocusedUpdate?.();
  }, [focusUpdate, idp, onFocusedUpdate]);
  const [confirming, setConfirming] = useState(false);
  const progressing = remote.starting || ["asking", "downloading", "staged", "requested", "waiting", "restarting"].includes(remote.progress.kind);
  const c1 = ceilings.full_trust_chat === "refused" || ceilings.full_trust_chat === "held" ? "refused" : "allowed";
  return (
    <div className={styles.detail} id={`detail-${row.id}`} ref={root}>
      {/* A device this one dials: Troubleshoot connection (U3). */}
      {row.fingerprint && hostsSessions(row) && row.reachability && (
        <TroubleshootConnection row={row} host={host} mesh={mesh} onPaste={onPaste ?? (() => {})} onToast={onToast ?? (() => {})} />
      )}
      <div>
        <div className={styles.detailTitle}>Advanced options</div>
        <SettingsCard className={styles.detailCard}>
          {row.fingerprint ? (
            <>
              <OptRow
                label="Messages to Full access sessions"
                labelId={`${idp}-chat-l`}
                tag={
                  <InfoTip label="Messages to Full access sessions">
                    Only matters while it may <b>chat with</b> mads here. Refused blocks its chat messages to sessions that
                    already run at Full access; other sessions are unaffected.
                  </InfoTip>
                }
                help={chatOn ? undefined : "Only matters at chat with."}
              >
                <SegmentedControl
                  value={c1}
                  options={[
                    { value: "allowed", label: "Allowed" },
                    { value: "refused", label: "Refused" },
                  ]}
                  onChange={(v) => onCeilings({ ...ceilings, full_trust_chat: v })}
                  aria-labelledby={`${idp}-chat-l`}
                  disabled={!chatOn || busy}
                />
              </OptRow>
              <OptRow
                label={<label htmlFor={`${idp}-trust`}>Highest session trust</label>}
                labelId={`${idp}-trust-l`}
                tag={
                  <InfoTip label="Highest session trust">
                    Caps the trust it can start a session at, or raise one to, while it may <b>control</b> or{" "}
                    <b>administer</b>. Anything below Full access also keeps it out of the agent's terminal.
                  </InfoTip>
                }
                help={controlOn ? undefined : "Only matters at control or administer."}
              >
                <Select
                  id={`${idp}-trust`}
                  value={ceilings.max_trust ?? ""}
                  options={TRUST_OPTIONS}
                  onChange={(v) => onCeilings({ ...ceilings, max_trust: v || undefined })}
                  disabled={!controlOn || busy}
                />
              </OptRow>
              {(version || remote.line || remote.error) && (
                <OptRow
                  id={`${idp}-version`}
                  label={version?.label ?? "Update"}
                  help={
                    <>
                      {version && (
                        <span className={styles.versionValue} data-version-value="">
                          {version.value}
                        </span>
                      )}
                      {version?.note && (
                        <span className={styles.versionNote} data-version-note="">
                          {version.note}
                        </span>
                      )}
                      {remote.line && (
                        <span className={styles.updateLine} data-update-progress={remote.progress.kind} data-tone={remote.line.tone} role="status">
                          {remote.line.text}
                        </span>
                      )}
                      {remote.error && (
                        <span className={styles.updateLine} data-tone="bad" role="alert" data-update-error="">
                          {remote.error}
                        </span>
                      )}
                    </>
                  }
                >
                  {remote.available && (
                    <>
                      <Button size="sm" variant="primary" disabled={progressing || busy} onClick={() => setConfirming(true)} data-update-button="">
                        {offer ? `Update to ${offer.target}` : "Update"}
                      </Button>
                      {remote.canStop && (
                        <Button size="sm" onClick={remote.stop} data-update-stop="">
                          Stop
                        </Button>
                      )}
                    </>
                  )}
                </OptRow>
              )}
              <OptRow
                stacked
                label="Fingerprint"
                help={
                  <>
                    <FingerprintGroups fingerprint={row.fingerprint} />
                    <span className={styles.fpHelp}>
                      Compare with the fingerprint next to <b>This device</b> on {row.name}.
                    </span>
                  </>
                }
              />
            </>
          ) : (
            <OptRow label="Not paired" help={`${row.name} was added before pairing: no key is pinned for it, so it can't use mads here.`}>
              <span />
            </OptRow>
          )}
          <div className={styles.detailFoot}>
            <span>{row.pairing?.paired_at ? `Paired ${dateTime(row.pairing.paired_at)}` : `Added ${dateTime(row.created_at)}`}</span>
            <span className={styles.spacer} />
            <Button size="sm" onClick={onRemove} id={`${idp}-remove`} disabled={!row.fingerprint}>
              Remove device…
            </Button>
          </div>
        </SettingsCard>
      </div>
      <div>
        <div className={styles.detailTitle}>Activity</div>
        <SettingsCard className={styles.detailCard}>
          {row.fingerprint ? (
            <ActivityList device={row.fingerprint} rows={rows} compact limit={14} />
          ) : (
            <p className={styles.activityEmpty}>Nothing yet.</p>
          )}
        </SettingsCard>
      </div>
      {offer && (
        <ConfirmDialog
          open={confirming}
          title={confirmCopy(row.name, offer.target).title}
          description={confirmCopy(row.name, offer.target).description}
          confirmLabel={confirmCopy(row.name, offer.target).confirm}
          confirmTone="primary"
          onConfirm={() => {
            setConfirming(false);
            remote.start();
          }}
          onCancel={() => setConfirming(false)}
        />
      )}
    </div>
  );
}
