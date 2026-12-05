import { useState } from "react";
import { requestOpenSettings } from "../../appNavigation";
import { Toast } from "../../components/Toast/Toast";
import { router } from "../../router/client";
import { setUpdateStatus } from "../settings/state/updateStore";
import { showVersion } from "../settings/state/updateView";
import { APP_ACTION_LABELS, describeAppUpdate, type AppUpdateAction, type AppUpdateState } from "./appUpdateView";
import { openUpdateNotes } from "./openUpdateNotes";
import { terminalsWarning } from "./useBusyTerminals";
import { useUpdateFlow, type UseUpdateFlow } from "./useUpdateFlow";
import styles from "./UpdateNotices.module.css";

/** How long "Updated to vX ✓" stays: long enough to reach What's new, short enough to stay out of the way. */
export const CONFIRMED_MS = 8000;

/**
 * The app-wide update notices (docs/RELEASES-DESIGN.md decisions 30-32): the
 * restarting screen, the countdown panel, the remote-update notice, and the
 * "Updated" and "Couldn't update" notices. Every notice has its ✕. Mounted
 * inside the ToastViewport, so the toasts stack with the others; the
 * persistent signals are the Settings dot and the About card, not this.
 */
export function UpdateNotices() {
  const flow = useUpdateFlow();
  return <UpdateNoticesView flow={flow} />;
}

export function UpdateNoticesView({ flow: f }: { flow: UseUpdateFlow }) {
  const restartVersion = f.switched ? f.switched.version : f.flow.kind === "restarting" ? f.flow.version : null;
  return (
    <>
      {restartVersion !== null && <RestartingScreen version={restartVersion} reloadKey={f.switched?.reloadKey} />}
      <FlowNotice f={f} />
      <OutcomeNotice f={f} />
      <AppNotice app={f.app} act={f.appAct} />
    </>
  );
}

/** Minimal full-window "Updating to vX…" while the Router is gone and the window is coming back. */
export function RestartingScreen({ version, reloadKey }: { version: string; reloadKey?: string }) {
  return (
    <div className={styles.restarting} role="status" aria-live="polite" data-testid="update-restarting">
      <div className={styles.logo}>mads</div>
      <span className={styles.spinner} aria-hidden="true" />
      <p className={styles.text}>{version ? `Updating to ${showVersion(version)}…` : "Updating…"}</p>
      {reloadKey && <p className={styles.hint}>Press {reloadKey} to reload this window.</p>}
    </div>
  );
}

function cancelRequest(): void {
  router
    .cancelUpdate()
    .then((s) => s?.stage && s.supervisor && setUpdateStatus(s))
    .catch(() => {});
}

function FlowNotice({ f }: { f: UseUpdateFlow }) {
  const { flow } = f;
  if (f.flowHidden) return null;
  if (flow.kind === "countdown") {
    const n = f.left ?? flow.seconds;
    return (
      <Toast
        tone="info"
        persistent
        title={flow.by ? `${flow.by} is updating this device · restarts in ${n}…` : `mads restarts in ${n}…`}
        description={["One restart updates services and app.", terminalsWarning(f.busyTerminals)].filter(Boolean).join(" ")}
        action={{ label: "Cancel", onClick: f.cancelCountdown }}
        onDismiss={f.hideFlow}
      />
    );
  }
  // A remote update's notice; a local one is About's to tell.
  if (flow.kind === "waiting" && flow.by) {
    return (
      <Toast
        tone="info"
        persistent
        title={`${flow.by} is updating this device to ${showVersion(flow.version)}`}
        description={flow.working > 0 ? `Waits for ${flow.working} ${flow.working === 1 ? "session" : "sessions"} to finish.` : "Starting in a moment."}
        action={{ label: "Cancel update", onClick: cancelRequest }}
        onDismiss={f.hideFlow}
      />
    );
  }
  return null;
}

function OutcomeNotice({ f }: { f: UseUpdateFlow }) {
  const o = f.outcome;
  if (!o) return null;
  if (o.kind === "confirmed") {
    return (
      <Toast
        tone="ok"
        title={`Updated to ${showVersion(o.version)} ✓`}
        duration={CONFIRMED_MS}
        moreActions={o.whatsNew ? [{ label: "What’s new", onClick: openUpdateNotes }] : undefined}
        onDismiss={f.dismissOutcome}
      />
    );
  }
  return (
    <Toast
      tone="bad"
      persistent
      title={`Couldn’t update to ${showVersion(o.version)}`}
      description={`mads went back to ${showVersion(o.from) || "the previous version"}.`}
      moreActions={[{ label: "Details", onClick: () => requestOpenSettings("about") }]}
      onDismiss={f.dismissOutcome}
    />
  );
}

/** The kinds of app state worth a notice beyond About: the app can't do its part on its own. */
const APP_NOTICE_KINDS: ReadonlySet<AppUpdateState["kind"]> = new Set(["needs_newer", "relaunch", "reopen", "failed", "legacy"]);

/**
 * The app's own half, when it needs a person: this version of mads needs a
 * newer app, or the new app is installed and can't relaunch itself. The
 * ordinary case (an update that replaces the app together with the services)
 * has no notice.
 */
function AppNotice({ app, act }: { app: AppUpdateState; act: (a: AppUpdateAction) => void }) {
  const [dismissed, setDismissed] = useState<string | null>(null);
  const view = APP_NOTICE_KINDS.has(app.kind) ? describeAppUpdate(app) : null;
  if (!view || !view.banner || dismissed === app.kind) return null;
  const first = view.actions[0];
  return (
    <Toast
      tone={view.tone === "info" ? "neutral" : view.tone}
      persistent
      title={view.title}
      description={view.description}
      action={first ? { label: APP_ACTION_LABELS[first], onClick: () => act(first) } : undefined}
      onDismiss={() => setDismissed(app.kind)}
    />
  );
}
