import { useEffect, useRef, useState } from "react";
import { Button } from "../../../components/Button/Button";
import { Switch } from "../../../components/Switch/Switch";
import { Disclosure } from "../../../components/Disclosure/Disclosure";
import { SettingRow } from "../SettingRow";
import type { AppInfo } from "../../../platform/appBridge";
import { SettingsCard } from "../SettingsCard";
import { StatusLine } from "../StatusLine";
import type { UseConfig } from "../state/useConfig";
import { useUpdateCheck } from "../state/useUpdateCheck";
import { describeUpdate, showVersion } from "../state/updateView";
import { checkedAgo, previewNotes, releasePageUrl } from "../state/updateNotes";
import { consumeNotesFocus, useNotesFocusRequest } from "../state/updateStore";
import { useAppUpdate } from "../../update/useAppUpdate";
import { APP_ACTION_LABELS, appUpdateText } from "../../update/appUpdateView";
import input from "../settingInput.module.css";
import styles from "./AboutSection.module.css";

export const DEFAULT_MANIFEST_URL = "https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json";

export interface AboutSectionProps {
  config: UseConfig;
}

/**
 * Version, updates, then what mads is. Opening Settings runs one update check
 * and the button runs another; the Update Service also checks on its own about
 * daily unless "Check for updates automatically" is off (decision 15).
 * Fuller About content (the sessions → pipelines → synthesis loop, links,
 * where data lives) comes in a later pass.
 */
export function AboutSection({ config }: AboutSectionProps) {
  const update = useUpdateCheck();
  const { currentVersion, status, result, checking, restarting, sawSupervised, acting, error } = update;
  const view = describeUpdate({ status, check: result, checking, restarting, sawSupervised });
  const app = useAppUpdate(status);
  // The ready app package is part of the one Update button (its prompt comes at the click), not a second button.
  const appView = app.state.kind === "ready" || app.state.kind === "available" ? null : app.view;

  // The notes: an available (or downloaded) update's, as a short preview; after
  // an update, the release that was just installed, folded away until asked for.
  const notesVersion = status?.stage.phase === "staged" ? status.stage.version : result?.latest_version ?? status?.check?.latest_version;
  const updated = status?.newest_known;
  const justUpdated =
    !view.notes && updated && currentVersion && showVersion(updated.version) === showVersion(currentVersion) && updated.notes
      ? { version: updated.version, notes: updated.notes }
      : null;
  const notesRef = useRef<HTMLDivElement>(null);
  const focusRequest = useNotesFocusRequest();
  const [notesOpen, setNotesOpen] = useState(false);
  const hasNotes = Boolean(view.notes || justUpdated);
  useEffect(() => {
    if (!hasNotes || !consumeNotesFocus()) return;
    setNotesOpen(true);
    notesRef.current?.scrollIntoView({ block: "center" });
  }, [hasNotes, focusRequest]);
  const checked = checkedAgo(result?.checked_at ?? status?.check?.checked_at ?? status?.newest_known?.checked_at);

  return (
    <div className={styles.panel}>
      <SettingsCard>
        <SettingRow label="mads" help={[`You’re on ${currentVersion || "—"}`, checked && `Last ${checked}`].filter(Boolean).join(" · ")}>
          <Button variant="secondary" size="sm" disabled={checking || restarting} onClick={update.check}>
            {checking ? "Checking…" : "Check for updates"}
          </Button>
        </SettingRow>
        {app.shell && <SettingRow label="App" help={appLabel(app.shell)} />}
        <div className={styles.update} data-testid="update-state">
          <div className={styles.headline}>
            <StatusLine tone={view.tone} testId="update-status">
              {view.text}
            </StatusLine>
            {view.chip && <span className={styles.chip}>{view.chip}</span>}
          </div>
          {view.progress && (
            <div className={styles.downloading}>
              {view.progress.total > 0 && (
                <progress className={styles.progress} value={view.progress.done} max={view.progress.total} aria-label="Download progress" />
              )}
              <span className={styles.fine} data-testid="update-progress">
                {view.progress.text}
              </span>
            </div>
          )}
          {view.notes && notesVersion && (
            <div ref={notesRef} data-testid="update-notes">
              <ReleaseNotes notes={view.notes} version={notesVersion} manifestUrl={status?.manifest_url} />
            </div>
          )}
          {justUpdated && (
            <div ref={notesRef} data-testid="update-notes">
              <Disclosure inline summary={`What’s new in ${showVersion(justUpdated.version)}`} defaultOpen={notesOpen}>
                <ReleaseNotes notes={justUpdated.notes} version={justUpdated.version} manifestUrl={status?.manifest_url} />
              </Disclosure>
            </div>
          )}
          {view.wait && (
            <div className={styles.waiting} data-testid="update-waiting">
              <span className={styles.spinner} aria-hidden="true" />
              <span className={styles.waitText}>
                <b>{view.wait.text}</b>
                {view.wait.hint && <span className={styles.fine}>{view.wait.hint}</span>}
              </span>
              {view.cancel && (
                <Button variant="ghost" size="sm" disabled={acting} onClick={update.cancel}>
                  Cancel
                </Button>
              )}
            </div>
          )}
          {(view.primary || (view.cancel && !view.wait)) && (
            <div className={styles.actions}>
              {view.primary && (
                <Button
                  variant={view.primary.action === "update" ? "primary" : "secondary"}
                  size="sm"
                  disabled={acting || view.primary.disabled}
                  onClick={view.primary.action === "update" ? update.update : update.download}
                >
                  {view.primary.label}
                </Button>
              )}
              {view.cancel && !view.wait && (
                <Button variant="ghost" size="sm" disabled={acting} onClick={update.cancel}>
                  Cancel
                </Button>
              )}
            </div>
          )}
          {appView && (
            <div className={styles.appUpdate} data-testid="app-update-state">
              <StatusLine tone={appView.tone === "info" ? "muted" : appView.tone} testId="app-update-status">
                {appUpdateText(appView)}
              </StatusLine>
              {appView.actions.length > 0 && (
                <div className={styles.actions}>
                  {appView.actions.map((a) => (
                    <Button key={a} variant={a === "release_page" ? "secondary" : "primary"} size="sm" onClick={() => app.act(a)}>
                      {APP_ACTION_LABELS[a]}
                    </Button>
                  ))}
                </div>
              )}
            </div>
          )}
          {view.appNotice && !appView && (
            <p className={styles.appNotice}>
              A new mads app version is available.{" "}
              <a href={view.appNotice.url} target="_blank" rel="noreferrer">
                See the release
              </a>
            </p>
          )}
          {error && <StatusLine tone="bad">{error}</StatusLine>}
        </div>
      </SettingsCard>
      <SettingsCard>
        <SettingRow
          label="Check for updates automatically"
          htmlFor="update-auto-check"
          help="About once a day. Updating always waits for your sessions to finish."
        >
          <Switch
            id="update-auto-check"
            checked={config.draft ? config.draft.update_auto_check !== false : true}
            disabled={!config.draft}
            onChange={(on) => void config.saveFields({ update_auto_check: on })}
          />
        </SettingRow>
        <SettingRow
          label="Download updates automatically"
          htmlFor="update-auto-download"
          help="About 200 MB per release, so Update is quick. Turn off on a metered connection."
        >
          <Switch
            id="update-auto-download"
            checked={config.draft ? config.draft.update_auto_download !== false : true}
            disabled={!config.draft}
            onChange={(on) => void config.saveFields({ update_auto_download: on })}
          />
        </SettingRow>
        {config.draft?.feature_flags.developer && <ManifestUrlRow config={config} />}
      </SettingsCard>
      <SettingsCard>
        <p className={styles.about}>
          mads orchestrates multi-agent development sessions, synthesizing retros and driving follow-up work across
          your workspaces.
        </p>
      </SettingsCard>
    </div>
  );
}

/**
 * An update's release notes: the first few lines as a short list, "+ N more"
 * for the rest, and "What's new in vX →" to the release page when the manifest
 * URL says where that is.
 */
export function ReleaseNotes({ notes, version, manifestUrl }: { notes: string; version: string; manifestUrl?: string }) {
  const [all, setAll] = useState(false);
  const { shown, rest } = previewNotes(notes);
  const page = releasePageUrl(manifestUrl, version);
  return (
    <div className={styles.notesBlock}>
      <ul className={styles.notes} data-testid="release-notes">
        {(all ? [...shown, ...rest] : shown).map((line, i) => (
          <li key={i}>{line}</li>
        ))}
      </ul>
      <div className={styles.notesLinks}>
        {rest.length > 0 && !all && (
          <button type="button" className={styles.linkButton} onClick={() => setAll(true)}>
            + {rest.length} more
          </button>
        )}
        {page && (
          <a href={page} target="_blank" rel="noreferrer">
            What’s new in {showVersion(version)} →
          </a>
        )}
      </div>
    </div>
  );
}

/** decision 17: point this at one release's manifest.json to try a prerelease. */
function ManifestUrlRow({ config }: { config: UseConfig }) {
  const saved = config.draft?.update_feed_url ?? "";
  const [value, setValue] = useState(saved);
  useEffect(() => setValue(saved), [saved]);
  if (!config.draft) return null;

  const commit = () => {
    const next = value.trim();
    if (next === saved) return;
    void config.saveFields({ update_feed_url: next || undefined });
  };

  return (
    <SettingRow
      label="Update manifest URL"
      htmlFor="update-manifest-url"
      help="Leave empty for the latest release. To try a prerelease, use that release’s manifest.json."
      error={config.fieldErrors.update_feed_url}
      stacked
    >
      <input
        id="update-manifest-url"
        type="text"
        spellCheck={false}
        className={`${input.input} ${input.mono}`}
        placeholder={DEFAULT_MANIFEST_URL}
        value={value}
        onChange={(e) => setValue(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === "Enter") commit();
        }}
      />
    </SettingRow>
  );
}

const APP_KINDS: Record<AppInfo["kind"], string> = { appimage: "AppImage", deb: "deb", mac: "macOS app", none: "no app" };

/** The app shell's own version, which can lag the services' until it is relaunched. */
export function appLabel(shell: AppInfo): string {
  return `${shell.version} (${APP_KINDS[shell.kind] ?? shell.kind})`;
}
