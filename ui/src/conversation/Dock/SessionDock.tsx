import type { ReactNode } from "react";
import type { AgentIndex } from "../../router/agentRef";
import type { PushTarget, Session, SessionTrust, Usage, WorktreeStatus } from "../../router/types";
import type { LandRepo, PushFacts } from "../Worktree/workState";
import { ContextRim } from "./ContextRim";
import { StatusLine } from "./StatusLine";
import styles from "./SessionDock.module.css";

/** Commit and Land (docs/SESSION-WORKTREES-DESIGN.md D4) — the same shape the retired ConversationHeader's `work` had. */
export interface DockWork {
  /** Opens the commit flow (one-click Commit or the Commit dialog — the caller decides). */
  onCommit: () => void;
  /**
   * Opens the Commit dialog itself, never a one-click Commit: for files off
   * the change list, which the dialog lists under "Changed by someone else"
   * (COMMIT-LAND-PUSH D6). Unset: those fixes fall back to the ⎇ popover.
   */
  onCommitDialog?: () => void;
  /**
   * Opens the Land confirmation (COMMIT-LAND-PUSH D12) — on that branch, or
   * the first landable one. Land always asks; nothing lands from a click.
   */
  onLand: (repo?: LandRepo) => void;
  /** The branches Land would act on (landRepos): the isolated session's own, linked worktrees from repo state. */
  land?: LandRepo[];
  /** Puts an editable message in the composer (tidy up / resolve / check). Never sends on its own. */
  onAskAgent?: (text: string) => void;
  /** A Land is in flight (useWorktreeCards().landing). */
  landing?: boolean;
  /** A one-click Commit is in flight (useWorktreeCards().committing). */
  committing?: boolean;
  /** Opens the push confirmation for a target (COMMIT-LAND-PUSH D5). Unset: no Push. */
  onPush?: (target: PushTarget) => void;
  /** A push from this view went through: 0 to push then means pushed, not "no remote". */
  pushed?: boolean;
  /**
   * What Push would send, from the repo state store (pushFacts,
   * COMMIT-LAND-PUSH D10) — never the record's counts. Undefined until the
   * store answers: no Push is offered meanwhile.
   */
  push?: PushFacts;
  /**
   * GET /sessions/{id}/worktree. Runs git, so the ⎇ popover calls it only on
   * opening, and only for a session working in place — to say why there's no
   * Land, and whose worktree it is when it's another session's. Keep it
   * stable (useCallback): the popover refetches when it changes.
   */
  loadStatus?: () => Promise<WorktreeStatus>;
}

/**
 * Props of the session dock — the edge-to-edge band at the bottom of the
 * conversation that replaces ConversationHeader (docs/SESSION-DOCK-TASKS.md,
 * mockup docs/mockups/composer-options.html §E / §E·Terminal T2).
 *
 * Layout, top to bottom: the context rim (2px hairline), `children`, the
 * status line. `sheet` floats above the dock (bottom: 100%, full width) and
 * never changes the dock's own height.
 */
export interface SessionDockProps {
  session: Session;
  /** Latest usage (turn_end frame, else session.last_usage). Absent → the rim is a plain hairline, no label. */
  usage?: Usage;
  /** Fallback context window for the rim (contextWindowForModel); usage.context_window wins. */
  contextWindow?: number;
  /** Chat only: the rim label's "Compact" link from 80%. Ignored in terminal mode. */
  onCompact?: () => void;

  /** Active view. Terminal adds the leading "💬 Chat" and the "⌘E compose" segments. */
  mode: "chat" | "terminal";
  /**
   * Switches view. Only the terminal-mode "💬 Chat" segment calls it (with
   * "chat"); in chat mode the view switch lives in the composer's + menu.
   */
  onModeChange: (mode: "chat" | "terminal") => void;
  /** Terminal only: the "⌘E compose" segment toggles the compose sheet. Absent → no segment. */
  onComposeToggle?: () => void;
  /** Terminal only: the compose sheet is open (the compose segment shows pressed). */
  composeOpen?: boolean;

  /** Personas by id and name (useAgentIndex), so the persona segment never prints an `agt_…` id. Undefined while loading. */
  agents?: AgentIndex;
  /** The session's resolved workspace *name* (useSessionWorkspace); unresolved → the folder's basename shows. */
  workspaceName?: string;
  /** The checkout's open branch for a session working in place (useCheckoutBranch). */
  checkoutBranch?: string;

  /** Live model switch (POST /sessions/{id}/model). Without discovered models the segment is static. */
  onChangeModel?: (model: string) => void;
  /** Live effort switch (POST /sessions/{id}/effort; "" = the harness default; label is the picked row's text). Absent → effort is a static segment. */
  onChangeEffort?: (effort: string, label: string) => void;
  /** Live trust switch (POST /sessions/{id}/trust). Absent → trust is a static segment. */
  onChangeTrust?: (trust: SessionTrust) => void;

  /** Commit/Land control and the ⎇ popover's buttons. Absent → no control (the ⎇ segment still shows). */
  work?: DockWork;

  /** The input region (chat: chips + composer row / expanded editor). Terminal: usually nothing. */
  children?: ReactNode;
  /** Floats above the dock over the xterm (terminal compose). Doesn't resize the dock or the PTY. */
  sheet?: ReactNode;
}

/**
 * The session dock: rim, input slot, status line — everything about the
 * session at the bottom edge, in both views. It is the narrow-ladder size
 * container: below ~700px persona/model/branch shorten and "Trust: " drops,
 * below ~520px persona/model go icon-only and the branch hides. The trust
 * value and the Commit/Land control never collapse.
 */
export function SessionDock(props: SessionDockProps) {
  const { usage, contextWindow, onCompact, mode, children, sheet } = props;
  return (
    <div className={styles.dock} data-testid="session-dock" data-mode={mode}>
      {sheet != null && sheet !== false && (
        <div className={styles.sheet} data-testid="dock-sheet">
          {sheet}
        </div>
      )}
      <ContextRim usage={usage} contextWindow={contextWindow} onCompact={mode === "chat" ? onCompact : undefined} />
      {children}
      <StatusLine {...props} />
    </div>
  );
}
