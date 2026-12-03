import { Banner } from "../../components/Banner/Banner";
import { describeUpdateBanner, type UpdateBannerAction, type UpdateBannerState } from "./updateBanner";
import { useUpdateBanner } from "./useUpdateBanner";

const LABELS: Record<UpdateBannerAction, string> = {
  restart_now: "Restart now",
  later: "Later",
  install_app: "Install app update",
  relaunch: "Relaunch",
  download_app: "Download app update",
  release_page: "Open release page",
};

/** The one app-wide banner for an update: pending, restarting, switched (then reload), rolled back, and the Electron app's own install, relaunch and needs-a-newer-app states. */
export function UpdateBanner() {
  const { state, act } = useUpdateBanner();
  return <UpdateBannerView state={state} onAction={act} />;
}

export function UpdateBannerView({ state, onAction }: { state: UpdateBannerState; onAction: (a: UpdateBannerAction) => void }) {
  const view = describeUpdateBanner(state);
  if (!view) return null;
  const [first, second] = view.actions;
  return (
    <Banner
      // A different state is a different condition: a dismissal of one must not hide the next.
      key={state.kind}
      active
      tone={view.tone}
      title={view.title}
      description={view.description}
      dismissible={view.dismissible}
      action={first ? { label: LABELS[first], onClick: () => onAction(first) } : undefined}
      secondaryAction={second ? { label: LABELS[second], onClick: () => onAction(second) } : undefined}
    />
  );
}
