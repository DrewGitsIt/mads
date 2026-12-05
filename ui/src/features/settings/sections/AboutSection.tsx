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
import { checkedAgo, releasePageUrl, truncateNotes } from "../state/updateNotes";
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
  const has = (a: (typeof view.actions)[number]) => view.actions.includes(a);
  const app = useAppUpdate(status);

  // The notes: an available (or downloaded) update's, expanded; after an
  // update, the release that was just installed, folded away until asked for.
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
        <SettingRow label="Version" help={[currentVersion || "—", checked].filter(Boolean).join(" · ")}>
          <Button variant="secondary" size="sm" disabled={checking || restarting} onClick={update.check}>
            {checking ? "Checking…" : "Check for updates"}
          </Button>
        </SettingRow>
        {app.shell && <SettingRow label="App" help={appLabel(app.shell)} />}
        <div className={styles.update} data-testid="update-state">
          <StatusLine tone={view.tone} testId="update-status">
            {view.text}
          </StatusLine>
          {view.progress && view.progress.total > 0 && (
            <progress
              className={styles.progress}
              value={view.progress.done}
              max={view.progress.total}
              aria-label="Download progress"
            />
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
          {view.actions.length > 0 && (
            <div className={styles.actions}>
              {has("download") && (
                <Button variant="primary" size="sm" disabled={acting} onClick={update.download}>
                  Download
                </Button>
              )}
              {has("restart_when_idle") && (
                <Button variant="primary" size="sm" disabled={acting} onClick={() => update.restart("when_idle")}>
                  Restart when idle
                </Button>
              )}
              {has("restart_now") && (
                <Button variant="secondary" size="sm" disabled={acting} onClick={() => update.restart("now")}>
                  Restart now
                </Button>
              )}
              {has("later") && (
                <Button variant="ghost" size="sm" disabled={acting} onClick={update.later}>
                  Later
                </Button>
              )}
            </div>
          )}
          {app.view && (
            <div className={styles.appUpdate} data-testid="app-update-state">
              <StatusLine tone={app.view.tone === "info" ? "muted" : app.view.tone} testId="app-update-status">
                {appUpdateText(app.view)}
              </StatusLine>
              {app.view.actions.length > 0 && (
                <div className={styles.actions}>
                  {app.view.actions.map((a) => (
                    <Button key={a} variant={a === "release_page" ? "secondary" : "primary"} size="sm" onClick={() => app.act(a)}>
                      {APP_ACTION_LABELS[a]}
                    </Button>
                  ))}
                </div>
              )}
            </div>
          )}
          {view.appNotice && !app.view && (
            <p className={styles.appNotice}>
              A new mads app version is available.{" "}
              <a href={view.appNotice.url} target="_blank" rel="noreferrer">
                See the release
              </a>
            </p>
          )}
          {error && <StatusLine tone="bad">{error}</StatusLine>}
        </div>
        <SettingRow
          label="Check for updates automatically"
          htmlFor="update-auto-check"
          help="About once a day. A check only reads the release list; downloading and restarting still wait for you."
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
          help="When a check finds a new release, mads downloads it in the background (about 200 MB), so Update only has to restart. Turn it off on a metered connection."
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
 * An update's release notes: the first lines, "+ N more" for the rest, and a
 * link to the release page when the manifest URL says where that is.
 */
export function ReleaseNotes({ notes, version, manifestUrl }: { notes: string; version: string; manifestUrl?: string }) {
  const [all, setAll] = useState(false);
  const { shown, rest, more } = truncateNotes(notes);
  const page = releasePageUrl(manifestUrl, version);
  return (
    <div className={styles.notesBlock}>
      <p className={styles.notes} data-testid="release-notes">
        {all ? `${shown}\n${rest}` : shown}
      </p>
      <div className={styles.notesLinks}>
        {more > 0 && !all && (
          <button type="button" className={styles.linkButton} onClick={() => setAll(true)}>
            + {more} more
          </button>
        )}
        {page && (
          <a href={page} target="_blank" rel="noreferrer">
            Full release notes on GitHub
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
