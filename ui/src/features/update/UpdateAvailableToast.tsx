import { useCallback, useState } from "react";
import { router } from "../../router/client";
import { requestOpenSettings } from "../../appNavigation";
import { Toast } from "../../components/Toast/Toast";
import { setUpdateStatus, useUpdateStatusSnapshot } from "../settings/state/updateStore";
import { openUpdateNotes } from "./openUpdateNotes";
import { availableTitle, DISMISSED_KEY, readKey, toastedUpdate, writeKey } from "./updateToast";

/** Long enough to read and decide; the timer pauses while the window is in the background. */
const TOAST_MS = 20_000;

/**
 * "mads vX is available · N changes": once per version, wherever the user is
 * in the app. Update starts the download About's button starts; What's new
 * opens Settings → About at the notes; Later (or the ✕, or the timer) just
 * dismisses. Dismissing records the version, so the toast never returns for
 * it and a newer version re-arms it; the Settings dot stays either way.
 * Nothing here reaches the network except the download the user asked for.
 */
export function UpdateAvailableToast() {
  const status = useUpdateStatusSnapshot();
  const [dismissed, setDismissed] = useState(() => readKey(DISMISSED_KEY));
  const update = toastedUpdate(status, dismissed);

  const dismiss = useCallback((version: string) => {
    writeKey(DISMISSED_KEY, version);
    setDismissed(version);
  }, []);

  if (!update) return null;
  const startUpdate = () => {
    // The same action About's Download is: a check (the service stages what its
    // last check found, and a restarted service has none) and then the download.
    router
      .checkForUpdate()
      .then(() => router.stageUpdate())
      .then((s) => s?.stage && setUpdateStatus(s))
      // Say what went wrong where About shows it, rather than losing it with the toast.
      .catch(() => requestOpenSettings("about"));
  };
  return (
    <Toast
      tone="info"
      title={availableTitle(update.version, update.notes)}
      duration={TOAST_MS}
      onDismiss={() => dismiss(update.version)}
      action={{ label: "Update", onClick: startUpdate }}
      moreActions={[
        { label: "What’s new", onClick: openUpdateNotes },
        { label: "Later", onClick: () => {} },
      ]}
    />
  );
}
