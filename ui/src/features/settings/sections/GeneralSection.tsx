import { useEffect, useState } from "react";
import { Switch } from "../../../components/Switch/Switch";
import { inAppShell } from "../../../platform/appBridge";
import { getBackgroundBridge, type BackgroundState } from "../../../platform/backgroundBridge";
import { SettingRow } from "../SettingRow";
import { SettingsCard } from "../SettingsCard";
import styles from "./GeneralSection.module.css";

type Field = "startOnLogin" | "quitToTray";

function message(e: unknown): string {
  return e instanceof Error && e.message ? e.message : "Couldn't change this setting.";
}

/**
 * How mads runs on this device: Start on login and Quit to tray. The app
 * shell holds both (ui/electron/background.ts), not the Router's config, so
 * they save as they change, are this device's alone, and are out of reach of
 * every other device on the mesh. A browser tab, or an app from before them,
 * says where they can be changed instead.
 */
export function GeneralSection() {
  const bridge = getBackgroundBridge();
  const [state, setState] = useState<BackgroundState | null>(null);
  const [saving, setSaving] = useState<Field | null>(null);
  const [errors, setErrors] = useState<Partial<Record<Field, string>>>({});

  useEffect(() => {
    if (!bridge) return;
    let live = true;
    bridge.get().then(
      (s) => {
        if (live) setState(s);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [bridge]);

  if (!bridge) {
    return (
      <SettingsCard>
        <p className={styles.note}>
          {inAppShell()
            ? "This version of the mads app can't start at login or keep running in the tray. Update the app (Settings › About mads) to change these here."
            : "Starting at login and keeping running in the tray are settings of the mads app on each device. Open Settings in the app to change them."}
        </p>
      </SettingsCard>
    );
  }
  if (!state) return null;

  const change = async (field: Field, on: boolean) => {
    setSaving(field);
    setErrors((e) => ({ ...e, [field]: undefined }));
    try {
      const next = field === "startOnLogin" ? await bridge.setStartOnLogin(on) : await bridge.setQuitToTray(on);
      if (next) setState(next);
    } catch (e) {
      setErrors((prev) => ({ ...prev, [field]: message(e) }));
    } finally {
      setSaving(null);
    }
  };

  const login = state.startOnLogin;
  const menuBar = state.trayPlace === "menu bar";
  const loginHelp = !login.available
    ? login.reason
    : login.needsApproval
      ? "Waiting for you to allow mads in System Settings › General › Login Items."
      : state.quitToTray
        ? `Open mads when you log in to this computer, in the ${state.trayPlace} with no window.`
        : "Open mads when you log in to this computer.";

  return (
    <div className={styles.panel}>
      <SettingsCard>
        <SettingRow label="Start on login" htmlFor="general-start-on-login" help={loginHelp} error={errors.startOnLogin}>
          <Switch
            id="general-start-on-login"
            checked={login.on}
            disabled={!login.available || saving === "startOnLogin"}
            onChange={(on) => void change("startOnLogin", on)}
          />
        </SettingRow>
        <SettingRow
          label={menuBar ? "Quit to menu bar" : "Quit to tray"}
          htmlFor="general-quit-to-tray"
          help={`Closing the window keeps mads and its sessions running, with an icon in the ${state.trayPlace}. Quit from there, or with ${menuBar ? "⌘Q" : "Ctrl+Q"}.`}
          error={errors.quitToTray}
        >
          <Switch
            id="general-quit-to-tray"
            checked={state.quitToTray}
            disabled={saving === "quitToTray"}
            onChange={(on) => void change("quitToTray", on)}
          />
        </SettingRow>
      </SettingsCard>
    </div>
  );
}
