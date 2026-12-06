import { useEffect } from "react";
import { Button } from "../../components/Button/Button";
import type { SessionAuth } from "../../router/types";
import { commandLine } from "./runBridge";
import { CopyCommand } from "./SignInDialog";
import styles from "./SignInDialog.module.css";

export interface RemoteSignInDialogProps {
  /** The signed-out login on the host; its `login` is the host's command. */
  auth: SessionAuth & { login: NonNullable<SessionAuth["login"]> };
  /** The provider's display name. */
  provider: string;
  /** The device the session lives on, as the UI names it. */
  host: string;
  /** The host's login reads signed in now (useSessionAuth, on its lane). */
  signedIn: boolean;
  /** The host signed in: close and say so. */
  onSignedIn: () => void;
  onClose: () => void;
}

/**
 * Sign in for a session on another device (mesh mode,
 * docs/AUTH-SIGNIN-DESIGN.md "Remote sessions"): its login lives on the
 * host, so there is nothing to run here. The dialog says so and shows the
 * host's command to run there. It never tells the Router the login is
 * signed in; the host announces that itself, and `signedIn` closes it.
 *
 * Stands in until sign-in is forwarded to the host.
 */
export function RemoteSignInDialog({ auth, provider, host, signedIn, onSignedIn, onClose }: RemoteSignInDialogProps) {
  useEffect(() => {
    function handleKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape") onClose();
    }
    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, [onClose]);

  useEffect(() => {
    if (signedIn) onSignedIn();
    // Once, on the flip: onSignedIn closes the dialog.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [signedIn]);

  return (
    <div className={styles.backdrop}>
      <div role="dialog" aria-modal="true" aria-labelledby="sign-in-title" className={styles.dialog}>
        <h2 id="sign-in-title" className={styles.title}>
          Sign in to {provider} on {host}
        </h2>
        <p className={styles.description}>
          This session runs on {host}. Its {provider} login is on that device, so sign in there. Once you have, your
          message is sent again.
        </p>
        <p className={styles.description}>Command to run on {host}:</p>
        <CopyCommand command={commandLine(auth.login.argv, auth.login.env)} />
        <div className={styles.actions}>
          <Button variant="ghost" onClick={onClose}>
            Close
          </Button>
        </div>
      </div>
    </div>
  );
}
