import { useCallback, useEffect, useRef, useState, type ChangeEvent, type KeyboardEvent } from "react";
import { HostScopeProvider } from "../../../router/hostScope";
import { clientForHost, recordSessionHosts, setMeshScope } from "../../../router/mesh";
import { refreshSessions } from "../../../router/sessionsStore";
import { HostPill } from "../pills/HostPill";
import { Button } from "../../../components/Button/Button";
import { ContentColumn } from "../../../components/ContentColumn/ContentColumn";
import { Popover } from "../../../components/Popover/Popover";
import { Toast } from "../../../components/Toast/Toast";
import { requestOpenSession } from "../../../appNavigation";
import { FLAGS } from "../../../featureFlags";
import { router, type RouterClient } from "../../../router/client";
import type {
  Agent,
  Config,
  CreateSessionPayload,
  Link,
  LinkRequest,
  Session,
  SessionDefaults,
  Workspace,
  WorktreeTenant,
  SessionHost,
} from "../../../router/types";
import { NEW_SESSION_PLACEHOLDER } from "../../../router/types";
import { LinkChooserDialog } from "../rail/LinkChooserDialog";
import { deviceOf } from "../links/linkDraft";
import { useProviderMatrix } from "../../settings/state/useProviderMatrix";
import { FolderPill, folderName, recentDirs } from "../pills/FolderPill";
import { AgentPill } from "../pills/AgentPill";
import { ModelPill } from "../pills/ModelPill";
import { TrustPill } from "../pills/TrustPill";
import { fullAccessOnly } from "../pills/trustLevels";
import type { StagedConfig } from "../pills/stagedConfig";
import { AttachmentChips } from "../../../components/Attachments/AttachmentChips";
import {
  handLaunchpadToSession,
  stagedForLaunchpad,
} from "../../../components/Attachments/stagedAttachments";
import { useStagedAttachments } from "../../../components/Attachments/useStagedAttachments";
import { useFileDrop } from "../../../components/Attachments/useFileDrop";
import { StagedLinkChips } from "./StagedLinkChips";
import { clearLaunchpadDraft, getLaunchpadDraft, setLaunchpadDraft } from "./launchpadDraft";
import { buildCreateSessionPayload, deriveSessionName } from "./sessionPayload";
import styles from "./Launchpad.module.css";

// Re-exported: callers and tests import it from here.
export { deriveSessionName };

/** A session named in a Launchpad note, opening it on click. */
function SessionLink({ session }: { session: WorktreeTenant }) {
  return (
    <button type="button" className={styles.noteLink} onClick={() => requestOpenSession(session.id)}>
      {session.name || session.id}
    </button>
  );
}

/**
 * What starting in another session's worktree means, by isolation: in place
 * shares the owner's branch (the owner lands it); a worktree branches from
 * the owner's branch, and its Land merges back into the owner's worktree.
 */
function OwnerNote({ owner, isolation }: { owner: WorktreeTenant; isolation?: string }) {
  const name = <SessionLink session={owner} />;
  return (
    <p className={styles.dirWarning} role="status" data-testid="dir-owner-note">
      This is {name}&rsquo;s worktree.{" "}
      {isolation === "current_dir" ? (
        <>You&rsquo;ll share its branch; changes land from {name}.</>
      ) : (
        <>
          A new worktree will branch from its branch, and Land goes back into {name}&rsquo;s worktree.
        </>
      )}
    </p>
  );
}

/**
 * Whether the staged pills differ from the user's saved Config defaults —
 * the condition for offering "Save as my defaults". Compared against Config,
 * not the resolved preview: once a pill is staged the preview reports the
 * staged value, which says nothing about what's saved.
 */
export function differsFromSaved(
  staged: StagedConfig,
  workspace: Workspace | undefined,
  cfg: Config,
): boolean {
  if (staged.dir !== undefined && (staged.dir !== cfg.default_dir || !!cfg.default_workspace)) {
    return true;
  }
  if (
    staged.workspace !== undefined &&
    workspace &&
    ((workspace.id !== cfg.default_workspace && workspace.name !== cfg.default_workspace) ||
      !!cfg.default_dir)
  ) {
    return true;
  }
  return (
    (staged.agent !== undefined && staged.agent !== cfg.default_agent) ||
    (staged.provider !== undefined &&
      (staged.provider !== cfg.default_provider || staged.model !== cfg.default_model)) ||
    (staged.trust !== undefined && staged.trust !== cfg.default_trust) ||
    (staged.isolation !== undefined && staged.isolation !== cfg.default_isolation)
  );
}

/** The staged pills written over cfg — what "Save as my defaults" PUTs. */
export function withStagedDefaults(
  cfg: Config,
  staged: StagedConfig,
  workspace: Workspace | undefined,
): Config {
  const next = { ...cfg };
  // Folder and workspace are one pill: saving either clears the other, or a
  // saved workspace's primary repo would silently outrank a saved folder.
  if (staged.dir !== undefined) {
    next.default_dir = staged.dir;
    next.default_workspace = "";
  } else if (staged.workspace !== undefined && workspace) {
    next.default_workspace = workspace.id;
    next.default_dir = "";
  }
  if (staged.agent !== undefined) next.default_agent = staged.agent;
  if (staged.provider !== undefined) {
    next.default_provider = staged.provider;
    next.default_model = staged.model;
  }
  if (staged.trust !== undefined) next.default_trust = staged.trust;
  if (staged.isolation !== undefined) next.default_isolation = staged.isolation;
  return next;
}

export interface LaunchpadProps {
  createSession: (payload: CreateSessionPayload) => Promise<Session>;
  onSessionCreated: (session: Session, goalText: string) => void;
  /** Pickable pool for "Link to session(s)…" (flag-gated) — optional so render sites without the rail's list still compile. */
  sessions?: Session[];
  /** Links touching `sessions`, so the link chooser can show which are already led. */
  links?: Link[];
  /** Defaults to the app's Router client; tests hand in a fake. */
  routerClient?: RouterClient;
}

export function Launchpad({
  createSession,
  onSessionCreated,
  sessions = [],
  links = [],
  routerClient = router,
}: LaunchpadProps) {
  // Seeded from the unsent draft, so leaving for a session and coming back
  // through "+ New session" picks up where the goal was left.
  const [initialDraft] = useState(getLaunchpadDraft);
  const [text, setText] = useState(initialDraft.text);
  // The keyboard hint under the goal shows while it's being written.
  const [focused, setFocused] = useState(false);
  const [staged, setStaged] = useState<StagedConfig>(initialDraft.staged);
  const setEffort = useCallback((effort: string | undefined) => setStaged((prev) => ({ ...prev, effort })), []);
  const [selectedWorkspace, setSelectedWorkspace] = useState<Workspace | undefined>(
    initialDraft.selectedWorkspace,
  );
  const [selectedAgent, setSelectedAgent] = useState<Agent | undefined>(initialDraft.selectedAgent);
  const [error, setError] = useState<string | null>(null);
  const [resolved, setResolved] = useState<SessionDefaults | undefined>();
  const [savedConfig, setSavedConfig] = useState<Config | undefined>();
  const [savingDefaults, setSavingDefaults] = useState(false);
  const [defaultsSaved, setDefaultsSaved] = useState(false);
  const [stagedLinks, setStagedLinks] = useState<LinkRequest[]>(initialDraft.stagedLinks);
  const [menuOpen, setMenuOpen] = useState(false);
  const [linkDialogOpen, setLinkDialogOpen] = useState(false);
  // In-flight create guard. Creating a session is slow by construction
  // (agent auto-selection runs Fast-Model calls inside the request, then the
  // child spawn waits for a readiness handshake) — without this, every Enter
  // press or button click in that multi-second window fires another real
  // POST /sessions (the incident: one goal, three sessions). The ref is the
  // synchronous arbiter (state updates don't land within a same-tick double
  // keypress); the state drives the disabled button and "Starting…" label.
  const [submitting, setSubmitting] = useState(false);
  const submittingRef = useRef(false);
  // Mesh mode (docs/MESH-MODE-DESIGN.md D6): the device the session starts
  // on. Undefined is this device. Not part of the saved draft: a peer that
  // was there last time may not be now.
  const [launchHost, setLaunchHost] = useState<SessionHost | undefined>();
  const remote = Boolean(launchHost);
  // Defaults, providers and the create itself come from the chosen device.
  const client = launchHost ? clientForHost(launchHost) : routerClient;
  const fileInputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    setLaunchpadDraft({ text, staged, selectedWorkspace, selectedAgent, stagedLinks });
  }, [text, staged, selectedWorkspace, selectedAgent, stagedLinks]);
  // Attached files upload to a draft at once — the session doesn't exist
  // yet — and POST /sessions moves them to it (attachment_draft). Staged
  // outside component state, so they survive navigating away and back.
  const stagedFiles = stagedForLaunchpad(routerClient);
  // Mesh mode: files go to the device the session will start on, and move
  // (upload again) if that changes before Start.
  useEffect(() => stagedFiles.retarget(client), [stagedFiles, client]);
  const attachments = useStagedAttachments(stagedFiles);
  const uploading = attachments.some((a) => a.status === "uploading");
  const { dragging, dropHandlers, onPaste } = useFileDrop((files) => stagedFiles.add(files));
  const { providers } = useProviderMatrix(client);

  useEffect(() => {
    let cancelled = false;
    client
      .getSessionDefaults(staged.workspace, staged.dir, staged.provider)
      .then((r) => {
        if (!cancelled) setResolved(r);
      })
      .catch(() => {
        if (!cancelled) setResolved(undefined);
      });
    return () => {
      cancelled = true;
    };
    // savedConfig: saving new defaults changes what an unstaged pill resolves to.
  }, [client, staged.workspace, staged.dir, staged.provider, savedConfig]);

  useEffect(() => {
    let cancelled = false;
    routerClient
      .getConfig()
      .then((cfg) => {
        if (!cancelled) setSavedConfig(cfg);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [routerClient]);

  useEffect(() => {
    if (!defaultsSaved) return;
    const t = setTimeout(() => setDefaultsSaved(false), 2500);
    return () => clearTimeout(t);
  }, [defaultsSaved]);

  async function saveDefaults() {
    setSavingDefaults(true);
    try {
      // Re-read rather than PUT the copy from mount: Settings may have
      // changed other fields since, and PUT /config replaces the whole row.
      const current = await routerClient.getConfig();
      const saved = await routerClient.updateConfig(
        withStagedDefaults(current, staged, selectedWorkspace),
      );
      setSavedConfig(saved);
      // The pills now resolve to exactly what was staged, shown as defaults.
      // Effort isn't a saved default: the staged level stays for this session.
      setStaged((prev) => ({ multiRepoPaths: prev.multiRepoPaths, effort: prev.effort }));
      setDefaultsSaved(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSavingDefaults(false);
    }
  }

  async function submit() {
    const trimmed = text.trim();
    if (trimmed === "" || submittingRef.current || stagedFiles.uploading()) return;
    const draft = stagedFiles.owner;
    const hasFiles = stagedFiles.readyIds().length > 0;
    submittingRef.current = true;
    setSubmitting(true);
    try {
      // Only links to sessions on this device (links never cross devices,
      // and a host refuses one that does): a draft staged before the list
      // placed every session on its device can still carry one elsewhere.
      const sameDevice = stagedLinks.filter((l) => {
        const other = l.granting_session_id === NEW_SESSION_PLACEHOLDER ? l.subject_session_id : l.granting_session_id;
        return deviceOf(sessions.find((s) => s.id === other)) === "";
      });
      const payload = buildCreateSessionPayload(trimmed, staged, {
          resolvedAgent: resolved?.agent?.value,
          links: remote ? [] : sameDevice,
          fullTrustOnly: fullAccessOnly(
            providers.find((p) => p.name === (staged.provider ?? resolved?.provider?.value))?.matrix,
          ),
          attachmentDraft: hasFiles && "draft" in draft ? draft.draft : undefined,
        });
      let session: Session;
      if (launchHost) {
        // Created on the peer, through this Router's /peers/{peer}/ proxy.
        // Tag it with its host before anything else reads it, and show All
        // devices, or the new session would open and then be missing from
        // the list.
        session = { ...(await client.createSession(payload)).session, host: launchHost };
        recordSessionHosts([session]);
      } else {
        session = await createSession(payload);
      }
      // Started: the whole draft goes, so the next new session begins from
      // the defaults again. On failure all of it stays — the server rolled
      // back the whole create, so it's still what the user wants to retry.
      setText("");
      setStaged({});
      setSelectedWorkspace(undefined);
      setSelectedAgent(undefined);
      setStagedLinks([]);
      clearLaunchpadDraft();
      // The files are the session's now: its composer's opening auto-send
      // carries them, and the launchpad starts a fresh draft.
      if (hasFiles) handLaunchpadToSession(session.id);
      if (launchHost) {
        // After the files are handed over: switching the list re-renders this
        // launchpad, and its chips must already point at the session, not at
        // the draft the peer just moved into it.
        setMeshScope("all");
        refreshSessions();
      }
      onSessionCreated(session, trimmed);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      submittingRef.current = false;
      setSubmitting(false);
    }
  }

  const effectiveIsolation = staged.isolation ?? resolved?.isolation?.value;
  const dirShown = resolved?.dir?.value;
  let dirWarning: string | null = null;
  if (resolved?.dir_status === "missing") {
    dirWarning = `${dirShown} doesn't exist on ${launchHost?.name ?? "this machine"} — choose another folder to start in.`;
  } else if (resolved?.dir_status === "plain") {
    // Commit and Land only reach the repos the agent touches, so say so
    // whatever the isolation (docs/COMMIT-LAND-PUSH-DESIGN.md D9). That
    // there's no worktree is the folder pill's to say: it shows the folder
    // forced to "in place", with the reason on hover.
    dirWarning = `${dirShown} isn't a git repository. You can work here, but changes can only be committed in the repos the agent touches.`;
  }
  const dirRepos = resolved?.dir_status === "plain" ? (resolved.dir_repos ?? []) : [];
  const dirOwner = resolved?.dir_status === "git" ? resolved.dir_owner_session : undefined;
  function changeHost(host: SessionHost | undefined) {
    if (host?.name === launchHost?.name) return;
    // Folders, workspaces, agents and models are per device: what was staged
    // for one means nothing (or something else) on another.
    setLaunchHost(host);
    setStaged({});
    setSelectedWorkspace(undefined);
    setSelectedAgent(undefined);
    setStagedLinks([]);
    setResolved(undefined);
  }

  function pickDir(dir: string) {
    setSelectedWorkspace(undefined);
    setStaged((prev) => ({ ...prev, dir, workspace: undefined }));
  }
  // Never offer to save a folder that isn't there: every later Start would fail.
  // Not for another device: these are this device's defaults (and its
  // config isn't reachable over the mesh).
  const canSaveDefaults =
    !remote &&
    !!savedConfig &&
    resolved?.dir_status !== "missing" &&
    differsFromSaved(staged, selectedWorkspace, savedConfig);

  function handleFilesSelected(e: ChangeEvent<HTMLInputElement>) {
    stagedFiles.add(Array.from(e.target.files ?? []));
    e.target.value = "";
  }

  function handleKeyDown(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      void submit();
    }
  }

  return (
    <div className={styles.launchpad}>
      <ContentColumn variant="narrow" className={styles.hero}>
        <div className={styles.header}>
          <h2 className={styles.title}>What can I help you with?</h2>
          <p className={styles.subtitle}>Describe your goal — I&rsquo;ll help you get there.</p>
        </div>

        <div
          className={[styles.box, dragging && styles.dropTarget].filter(Boolean).join(" ")}
          {...dropHandlers}
        >
          <textarea
            className={styles.input}
            rows={3}
            aria-label="Describe your goal"
            placeholder="e.g. The deploy script fails on the new Ubuntu runners — help me figure out why"
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={handleKeyDown}
            onPaste={onPaste}
            onFocus={() => setFocused(true)}
            onBlur={() => setFocused(false)}
          />
          {/* Outside the field, so it can never be sent: once the placeholder
              is gone, the keys are a note under the text being written. It
              keeps its line while the field has text and only fades with
              focus, so clicking in and out never moves the box. */}
          {text !== "" && (
            <div
              className={styles.keyHint}
              aria-hidden="true"
              data-testid="launchpad-key-hint"
              data-shown={focused || undefined}
            >
              <kbd>↵</kbd> to start, <kbd>⇧↵</kbd> for a new line
            </div>
          )}
          <AttachmentChips
            items={attachments}
            thumbnailUrl={(a) =>
              a.attachment?.thumbnail
                ? stagedFiles.attachmentUrl(a.attachment.id, "thumbnail")
                : undefined
            }
            onRemove={(key) => stagedFiles.remove(key)}
          />
          <div className={styles.actions}>
            <div className={styles.attachGroup}>
              <input
                ref={fileInputRef}
                type="file"
                multiple
                aria-label="Attach files"
                className={styles.fileInput}
                onChange={handleFilesSelected}
              />
              <button
                type="button"
                className={[styles.attachLink, styles.noWrap].join(" ")}
                onClick={() => fileInputRef.current?.click()}
              >
                <span aria-hidden="true">📎</span> Attach files
              </button>
              <span className={styles.attachHint}>or drop / paste</span>
            </div>
            <div className={styles.sendGroup}>
              {FLAGS.linkedSessions ? (
                <div className={[styles.splitButton, styles.noWrap].join(" ")}>
                  <Button
                    variant="primary"
                    className={styles.splitMain}
                    disabled={text.trim() === "" || submitting || uploading}
                    aria-label={submitting || stagedLinks.length > 0 ? undefined : "Start session"}
                    onClick={() => void submit()}
                  >
                    {submitting ? "Starting…" : stagedLinks.length > 0 ? "Start & link" : "Start"}
                  </Button>
                  <Popover
                    open={menuOpen}
                    onClose={() => setMenuOpen(false)}
                    className={styles.startMenu}
                    anchor={
                      <Button
                        variant="primary"
                        className={styles.splitArrow}
                        aria-label="More start options"
                        aria-haspopup="menu"
                        aria-expanded={menuOpen}
                        onClick={() => setMenuOpen((open) => !open)}
                      >
                        ▾
                      </Button>
                    }
                  >
                    <button
                      type="button"
                      role="menuitem"
                      className={styles.menuItem}
                      disabled={sessions.length === 0 || remote}
                      onClick={() => {
                        // Close the menu before opening the dialog — both
                        // listen for document-level Escape; don't stack them.
                        setMenuOpen(false);
                        setLinkDialogOpen(true);
                      }}
                    >
                      Link to session(s)…
                      {remote ? (
                        <span className={styles.menuHint}>Links stay on one device</span>
                      ) : (
                        sessions.length === 0 && <span className={styles.menuHint}>No other sessions to link yet</span>
                      )}
                    </button>
                  </Popover>
                </div>
              ) : (
                <Button
                  variant="primary"
                  className={styles.noWrap}
                  disabled={text.trim() === "" || submitting || uploading}
                  aria-label={submitting ? undefined : "Start session"}
                  onClick={() => void submit()}
                >
                  {submitting ? "Starting…" : "Start"}
                </Button>
              )}
            </div>
          </div>
          <StagedLinkChips
            links={stagedLinks}
            sessions={sessions}
            onRemove={(subjectId) =>
              setStagedLinks((prev) => prev.filter((l) => l.subject_session_id !== subjectId))
            }
          />
        </div>

        <HostScopeProvider host={launchHost}>
        <div className={styles.pills}>
          <HostPill value={launchHost} onChange={changeHost} />
          <FolderPill
            dir={staged.dir}
            workspace={staged.workspace}
            resolvedDir={resolved?.dir}
            resolvedWorkspace={resolved?.workspace}
            recent={recentDirs(sessions.filter((s) => hostName(s) === launchHost?.name))}
            onPickDir={pickDir}
            onPickWorkspace={(ws) => {
              setSelectedWorkspace(ws);
              setStaged((prev) => ({ ...prev, workspace: ws.name, dir: undefined }));
            }}
            isolation={staged.isolation}
            resolvedIsolation={resolved?.isolation}
            onIsolationChange={(isolation) => setStaged((prev) => ({ ...prev, isolation }))}
            dirStatus={resolved?.dir_status}
            repos={selectedWorkspace?.repos}
            selectedRepoPaths={staged.multiRepoPaths}
            onRepoPathsChange={(paths) => setStaged((prev) => ({ ...prev, multiRepoPaths: paths }))}
          />
          {/* Redesign §4/§6: the persona is an *override*, not a *selection* —
           *  default is Auto (server-side Fast Model pick over the persona
           *  registry). A concrete persona override, selected from the
           *  Library's Personas shelf, is honored and replaces the pick. */}
          <AgentPill
            value={staged.agent}
            resolved={resolved?.agent}
            onChange={(agent) => {
              setSelectedAgent(agent);
              setStaged((prev) => ({ ...prev, agent: agent.id }));
            }}
            onAuto={() => {
              setSelectedAgent(undefined);
              setStaged((prev) => ({ ...prev, agent: "auto" }));
            }}
          />
          <ModelPill
            provider={staged.provider}
            model={staged.model}
            resolved={resolved?.model}
            resolvedProvider={resolved?.provider?.value}
            onChange={(provider, model) =>
              setStaged((prev) => ({ ...prev, provider, model: model.id }))
            }
            effort={staged.effort}
            onEffortChange={setEffort}
          />
          <TrustPill
            value={staged.trust}
            resolved={resolved?.trust}
            matrix={
              providers.find((p) => p.name === (staged.provider ?? resolved?.provider?.value))
                ?.matrix
            }
            provider={staged.provider ?? resolved?.provider?.value}
            agentPermissions={selectedAgent?.permissions}
            intentMatrix={
              providers.find((p) => p.name === (staged.provider ?? resolved?.provider?.value))
                ?.intents
            }
            onChange={(trust) => setStaged((prev) => ({ ...prev, trust }))}
          />
        </div>
        </HostScopeProvider>

        {dirWarning && (
          <p className={styles.dirWarning} role="status">
            {dirWarning}
            {dirRepos.length > 0 && (
              <>
                {" "}
                Start in one of its repos instead:{" "}
                {dirRepos.map((repo, i) => (
                  <span key={repo}>
                    {i > 0 && " · "}
                    <button type="button" className={styles.noteLink} title={repo} onClick={() => pickDir(repo)}>
                      {folderName(repo)}
                    </button>
                  </span>
                ))}
              </>
            )}
          </p>
        )}
        {!dirWarning && dirOwner && <OwnerNote owner={dirOwner} isolation={effectiveIsolation} />}

        {defaultsSaved ? (
          <p className={styles.defaultsSaved} role="status">
            Saved as your defaults
          </p>
        ) : (
          canSaveDefaults && (
            <button
              type="button"
              className={styles.saveDefaults}
              disabled={savingDefaults}
              onClick={() => void saveDefaults()}
            >
              Save as my defaults
            </button>
          )
        )}

        {resolved?.workspace &&
          [resolved.agent, resolved.model, resolved.isolation].some(
            (f) => f.source === "workspace",
          ) && <p className={styles.inheritLine}>Inherits from {resolved.workspace} defaults</p>}

        {FLAGS.linkedSessions && linkDialogOpen && (
          <LinkChooserDialog
            sessionIds={[]}
            host={launchHost}
            sessions={sessions}
            links={links}
            routerClient={router}
            stagedHolder={{
              label: "This session (not started yet)",
              onStage: (requests) => {
                setStagedLinks(requests);
                setLinkDialogOpen(false);
              },
            }}
            initialSubjectIds={stagedLinks.map((l) => l.subject_session_id)}
            initialPreset={
              stagedLinks[0]?.preset === "monitor" || stagedLinks[0]?.preset === "leader"
                ? stagedLinks[0].preset
                : undefined
            }
            onClose={() => setLinkDialogOpen(false)}
          />
        )}

        {error && (
          <Toast
            tone="bad"
            title="Couldn't start session"
            description={error}
            onDismiss={() => setError(null)}
          />
        )}
      </ContentColumn>
    </div>
  );
}

/** The peer a listed session lives on, or undefined for this device. */
function hostName(s: Session): string | undefined {
  return s.host && !s.host.self ? s.host.name : undefined;
}
