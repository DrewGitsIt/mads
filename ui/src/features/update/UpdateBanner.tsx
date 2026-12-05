import { Banner } from "../../components/Banner/Banner";
import { Button } from "../../components/Button/Button";
import type { AppUpdateState } from "./appUpdateView";
import { APP_ACTION_LABELS } from "./appUpdateView";
import { describeUpdateBanner, type UpdateBannerAction, type UpdateBannerState } from "./updateBannerState";
import { useUpdateBanner } from "./useUpdateBanner";
import styles from "./UpdateBanner.module.css";

const LABELS: Record<UpdateBannerAction, string> = {
  restart_now: "Restart now",
  later: "Later",
  whats_new: "What’s new",
  ...APP_ACTION_LABELS,
};

const GLYPH = { ok: "✓", info: "…", warn: "!", bad: "✕" } as const;

/**
 * The one app-wide banner for an update: the services' restart and the
 * Electron app's own install, as steps of one update. It shows pending,
 * restarting, switched (then reload), rolled back, and the app's install,
 * relaunch and needs-a-newer-app states.
 */
export function UpdateBanner() {
  const { state, app, act } = useUpdateBanner();
  return <UpdateBannerView state={state} app={app} onAction={act} />;
}

export function UpdateBannerView({ state, app = { kind: "none" }, onAction }: { state: UpdateBannerState; app?: AppUpdateState; onAction: (a: UpdateBannerAction) => void }) {
  const view = describeUpdateBanner(state, app);
  if (!view) return null;
  const numbered = view.steps.length > 1;
  return (
    <Banner
      // A different state is a different condition: a dismissal of one must not hide the next.
      key={`${state.kind}/${app.kind}`}
      active
      large
      tone={view.tone}
      title={view.title}
      description={view.description}
      dismissible={view.dismissible}
    >
      <ol className={styles.steps} data-update-steps="">
        {view.steps.map((step, i) => (
          <li key={step.name} className={styles.step} data-step={step.name} data-tone={step.tone}>
            <span className={styles.glyph} aria-hidden="true">
              {numbered ? i + 1 : GLYPH[step.tone]}
            </span>
            <span className={styles.stepText}>
              <b>{step.name}</b> {step.text}
            </span>
            {step.actions.length > 0 && (
              <span className={styles.stepActions}>
                {step.actions.map((a) => (
                  <Button key={a} variant="ghost" size="sm" onClick={() => onAction(a)}>
                    {LABELS[a]}
                  </Button>
                ))}
              </span>
            )}
          </li>
        ))}
      </ol>
    </Banner>
  );
}
