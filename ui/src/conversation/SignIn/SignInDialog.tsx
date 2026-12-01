import { useEffect, useRef, useState, type FormEvent } from "react";
import { Button } from "../../components/Button/Button";
import { getLinkOpener } from "../../platform/links";
import { SignInRefusedError, type RouterClient } from "../../router/client";
import type { SessionAuth, SignIn, SignInPrompt } from "../../router/types";
import type { ShellHostBridge } from "../TerminalRenderer/ptyBridge";
import { TerminalView } from "../TerminalRenderer/TerminalView";
import { commandLine, RunBridge } from "./runBridge";
import styles from "./SignInDialog.module.css";

export interface SignInDialogProps {
  /** The signed-out login: `sign_in` runs it headless; else its `login` runs in a terminal here. */
  auth: SessionAuth;
  sessionId: string;
  /** The provider's display name. */
  provider: string;
  /** The device a remote session lives on, as the UI names it; absent for this device's own. */
  host?: string;
  routerClient: RouterClient;
  /** window.mads.shell; the terminal fallback's, absent outside Electron. */
  shellHost: ShellHostBridge | undefined;
  /** The login reads signed in now (useSessionAuth: account.auth_changed). */
  signedIn?: boolean;
  /** Signed in: close and say so. */
  onSignedIn: () => void;
  onClose: () => void;
}

/**
 * Signing back in. A provider whose login runs headless (SessionAuth.sign_in,
 * docs/SIGNIN-ANYWHERE-DESIGN.md) gets the same dialog for a session here
 * and one on another device: the login's CLI runs on the session's host and
 * this dialog carries its prompts to the browser. One without it keeps the
 * terminal running its login command (docs/AUTH-SIGNIN-DESIGN.md), here
 * only; a remote session's shows RemoteSignInDialog instead.
 */
export function SignInDialog(props: SignInDialogProps) {
  const { onClose } = props;
  useEffect(() => {
    function handleKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape") onClose();
    }
    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, [onClose]);

  const { auth } = props;
  return (
    <div className={styles.backdrop}>
      <div role="dialog" aria-modal="true" aria-labelledby="sign-in-title" className={styles.dialog}>
        <h2 id="sign-in-title" className={styles.title}>
          Sign in to {props.provider}
          {props.host ? ` on ${props.host}` : ""}
        </h2>
        {auth.sign_in ? (
          <FlowSignIn {...props} />
        ) : auth.login ? (
          <TerminalSignIn {...props} login={auth.login} />
        ) : null}
      </div>
    </div>
  );
}

/** When a sign-in with no loopback URL yet falls back to a pasted code. */
export const ASK_CODE_AFTER_MS = 5000;

const ENDED = new Set<SignIn["state"]>(["failed", "timed_out", "cancelled"]);

function openURL(url: string) {
  // Electron's links.open, or a new tab in a browser window.
  void getLinkOpener().open(url);
}

function copy(text: string) {
  return navigator.clipboard?.writeText(text) ?? Promise.resolve();
}

function sleep(ms: number) {
  return new Promise((r) => setTimeout(r, ms));
}

/**
 * The headless flow: start the sign-in on the session's host, follow it
 * (the Router's long-poll), and show what it asks. A loopback URL opens in
 * the browser (for a remote session, after this device listens for its
 * redirect); a device code is shown to type on the provider's page; a code
 * the page shows is pasted back. Closing cancels it. Only the CLI's exit
 * says signed in, never what the browser showed.
 */
function FlowSignIn({ sessionId, provider, host, routerClient, signedIn, onSignedIn, onClose }: SignInDialogProps) {
  const [attempt, setAttempt] = useState(0);
  const [view, setView] = useState<SignIn>();
  const viewRef = useRef<SignIn>(undefined);
  // The sign-in this dialog still follows; cleared when it closes or tries
  // again, so a late answer (the forward's) acts on nothing.
  const activeRef = useRef<string>(undefined);
  const [startError, setStartError] = useState<string>();
  const [alreadySignedIn, setAlreadySignedIn] = useState(false);
  // The user chose to paste, or the forward couldn't listen.
  const [pasteMode, setPasteMode] = useState(false);
  const [forward, setForward] = useState<"none" | "opening" | "open" | "failed">("none");
  // ASK_CODE_AFTER_MS passed since the start.
  const [late, setLate] = useState(false);
  const [askOpened, setAskOpened] = useState(false);
  const [code, setCode] = useState("");
  const [codeError, setCodeError] = useState<string>();
  const [sending, setSending] = useState(false);
  const [copied, setCopied] = useState<"link" | "code">();
  const [pageOpened, setPageOpened] = useState(false);
  const done = useRef(false);

  useEffect(() => {
    let live = true;
    const ac = new AbortController();
    setView(undefined);
    viewRef.current = undefined;
    setStartError(undefined);
    setAlreadySignedIn(false);
    setPasteMode(false);
    setForward("none");
    setLate(false);
    setAskOpened(false);
    setPageOpened(false);
    setCode("");
    setCodeError(undefined);
    activeRef.current = undefined;
    const show = (v: SignIn) => {
      viewRef.current = v;
      activeRef.current = v.id;
      setView(v);
    };
    const timer = setTimeout(() => live && setLate(true), ASK_CODE_AFTER_MS);
    void (async () => {
      let cur: SignIn;
      try {
        cur = await routerClient.startSignIn(sessionId);
      } catch (err) {
        if (!live) return;
        if (err instanceof SignInRefusedError && err.code === "not_signed_out") {
          // The host signs in only a login that reads signed out: this one
          // has recovered since (another sign-in, or a turn that worked).
          setAlreadySignedIn(true);
        } else if (err instanceof SignInRefusedError && err.code === "sign_in_in_progress") {
          setStartError(err.holderIsHost ? `A sign-in is in progress on ${host ?? "this device"}.` : `A sign-in is in progress from ${err.holder}.`);
        } else {
          setStartError(err instanceof Error ? err.message : String(err));
        }
        return;
      }
      if (!live) {
        // Closed while it started: it isn't wanted.
        void routerClient.cancelSignIn(sessionId, cur.id).catch(() => undefined);
        return;
      }
      show(cur);
      while (live && !ENDED.has(cur.state) && cur.state !== "signed_in") {
        try {
          cur = await routerClient.getSignIn(sessionId, cur.id, cur.version, ac.signal);
        } catch (err) {
          if (!live) return;
          if (err instanceof SignInRefusedError && err.status === 404) {
            show({ ...cur, state: "failed", reason: "This sign-in is gone." });
            return;
          }
          await sleep(1000);
          continue;
        }
        if (live) show(cur);
      }
    })();
    return () => {
      live = false;
      activeRef.current = undefined;
      ac.abort();
      clearTimeout(timer);
      const v = viewRef.current;
      if (v && !ENDED.has(v.state) && v.state !== "signed_in") {
        void routerClient.cancelSignIn(sessionId, v.id).catch(() => undefined);
      }
    };
  }, [attempt, routerClient, sessionId, host]);

  useEffect(() => {
    if ((view?.state === "signed_in" || signedIn) && !done.current) {
      done.current = true;
      onSignedIn();
    }
  }, [view?.state, signedIn, onSignedIn]);

  const prompts = view?.prompts ?? [];
  const loopback = prompts.find((p) => p.kind === "open_url" && p.loopback);
  const showCode = prompts.find((p) => p.kind === "show_code");
  const ask = view?.paste ? prompts.find((p) => p.kind === "ask_code") : undefined;
  const plain = prompts.find((p) => p.kind === "open_url" && !p.loopback);
  const asking = !!ask && (pasteMode || forward === "failed");

  // 5 s and still no loopback URL: the code it is, for good. A loopback URL
  // that turns up later neither hides the field nor opens another tab.
  useEffect(() => {
    if (late && ask && !loopback && !pasteMode) setPasteMode(true);
  }, [late, ask, loopback, pasteMode]);

  // A loopback URL opens once; a remote session's only once this device
  // listens for where it redirects.
  useEffect(() => {
    if (!view || !loopback?.loopback || asking || forward !== "none") return;
    if (!host) {
      setForward("open");
      openURL(loopback.url!);
      return;
    }
    setForward("opening");
    const { port, path } = loopback.loopback;
    const id = view.id;
    routerClient.openSignInForward({ session_id: sessionId, sign_in_id: id, port, path }).then(
      () => {
        // Closed, retried or over while the forward was set up: no browser.
        const cur = viewRef.current;
        if (activeRef.current !== id || !cur || ENDED.has(cur.state) || cur.state === "signed_in") return;
        setForward("open");
        openURL(loopback.url!);
      },
      () => setForward("failed"),
    );
  }, [view, loopback, asking, forward, host, routerClient, sessionId]);

  // The page that shows the code to paste opens as the paste field does.
  useEffect(() => {
    if (asking && ask?.url && !askOpened) {
      setAskOpened(true);
      openURL(ask.url);
    }
  }, [asking, ask, askOpened]);

  function flash(what: "link" | "code") {
    setCopied(what);
    setTimeout(() => setCopied(undefined), 1500);
  }

  async function submitCode(e: FormEvent) {
    e.preventDefault();
    if (!view || !code.trim()) return;
    setSending(true);
    setCodeError(undefined);
    try {
      await routerClient.pasteSignInCode(sessionId, view.id, code.trim());
    } catch (err) {
      setCodeError(err instanceof Error ? err.message : String(err));
    } finally {
      setSending(false);
    }
  }

  const ended = view && ENDED.has(view.state);
  let body;
  if (alreadySignedIn) {
    body = (
      <p className={styles.description} role="status">
        {provider}
        {host ? ` on ${host}` : ""} is already signed in.
      </p>
    );
  } else if (startError) {
    body = (
      <p className={styles.failed} role="status">
        {startError}
      </p>
    );
  } else if (!view) {
    body = (
      <p className={styles.description} role="status">
        Starting…
      </p>
    );
  } else if (ended) {
    body = (
      <p className={styles.failed} role="status">
        {view.reason || (view.state === "timed_out" ? "The sign-in took too long." : "Sign-in didn't finish")}
      </p>
    );
  } else if (view.state === "finishing" || view.state === "signed_in") {
    body = (
      <p className={styles.description} role="status">
        Finishing…
      </p>
    );
  } else if (asking) {
    body = (
      <form className={styles.form} onSubmit={submitCode}>
        <p className={styles.description}>
          Sign in on the page that opened, then paste the code it shows here.
          {forward === "failed" ? " (This device couldn't take the browser's answer for " + (host ?? "the session's device") + ".)" : ""}
        </p>
        <div className={styles.codeRow}>
          <input
            className={styles.codeInput}
            aria-label="Code"
            autoFocus
            value={code}
            onChange={(e) => setCode(e.target.value)}
            spellCheck={false}
            autoComplete="off"
          />
          <Button type="submit" variant="primary" disabled={sending || !code.trim()}>
            Sign in
          </Button>
        </div>
        {codeError && (
          <p className={styles.failed} role="status">
            {codeError}
          </p>
        )}
        <div>
          <button type="button" className={styles.link} onClick={() => ask?.url && openURL(ask.url)}>
            Open the page again
          </button>
        </div>
      </form>
    );
  } else if (showCode?.code) {
    body = <ShowCode prompt={showCode} opened={pageOpened} copied={copied === "code"} onOpened={() => setPageOpened(true)} onCopied={() => flash("code")} />;
  } else if (loopback || plain) {
    const url = (loopback ?? plain)!.url!;
    body = (
      <>
        <p className={styles.description} role="status">
          {forward === "opening"
            ? "Getting ready…"
            : forward === "failed"
              ? `This device couldn't take the browser's answer for ${host ?? "the session's device"}, and ${provider} takes no pasted code.`
              : `Finish signing in to ${provider} in your browser.`}
        </p>
        <div className={styles.links}>
          <button type="button" className={styles.link} onClick={() => openURL(url)}>
            Open again
          </button>
          <button type="button" className={styles.link} onClick={() => void copy(url).then(() => flash("link"))}>
            {copied === "link" ? "Copied" : "Copy link"}
          </button>
          {ask && (
            <button type="button" className={styles.link} onClick={() => setPasteMode(true)}>
              Paste a code instead
            </button>
          )}
        </div>
      </>
    );
  } else {
    body = (
      <p className={styles.description} role="status">
        {late ? `Waiting for ${provider}…` : "Starting…"}
      </p>
    );
  }

  return (
    <>
      {body}
      <div className={styles.actions}>
        <Button variant="ghost" onClick={onClose}>
          {ended || startError || alreadySignedIn ? "Close" : "Cancel"}
        </Button>
        {(ended || startError) && !alreadySignedIn && (
          <Button variant="primary" onClick={() => setAttempt((n) => n + 1)}>
            Try again
          </Button>
        )}
      </div>
    </>
  );
}

/** A device code to type on the provider's page: copied first, the page opened with it. */
function ShowCode({
  prompt,
  opened,
  copied,
  onOpened,
  onCopied,
}: {
  prompt: SignInPrompt;
  opened: boolean;
  copied: boolean;
  onOpened: () => void;
  onCopied: () => void;
}) {
  let where = "the sign-in page";
  try {
    where = new URL(prompt.url!).host;
  } catch {
    // keep the plain words
  }
  function open() {
    onOpened();
    openURL(prompt.url!);
  }
  return (
    <>
      <p className={styles.description}>Enter this code at {where}:</p>
      <div className={styles.command}>
        <code className={styles.deviceCode}>{prompt.code}</code>
        <button
          type="button"
          className={styles.copy}
          onClick={() =>
            void copy(prompt.code!).then(() => {
              onCopied();
              // The first copy opens the page, so the code is in hand there.
              if (!opened) open();
            })
          }
        >
          {copied ? "Copied" : "Copy code"}
        </button>
      </div>
      <div className={styles.links}>
        <button type="button" className={styles.link} onClick={open}>
          Open page
        </button>
      </div>
    </>
  );
}

/**
 * The provider's own login command in a small terminal (a provider with no
 * headless flow, this device only). The CLI opens the browser itself; a flow
 * that asks for a pasted code works because it is a real pty. Exit 0 tells
 * the Router the login is signed in, which clears every session on it. Any
 * other exit keeps the dialog open to try again.
 *
 * Without the shell host (a browser preview) there is nothing to run the
 * command in, so the dialog shows it to copy. A successful turn after a
 * Retry clears the signed-out state on its own.
 *
 * A backdrop click doesn't close it: that would kill a login mid-browser.
 */
function TerminalSignIn({
  auth,
  login,
  routerClient,
  shellHost,
  onSignedIn,
  onClose,
}: SignInDialogProps & { login: NonNullable<SessionAuth["login"]> }) {
  // Each try is a fresh TerminalView (and so a fresh command); the old one's
  // unmount ends whatever it was running.
  const [attempt, setAttempt] = useState(0);
  const [state, setState] = useState<"running" | "failed" | "finishing">("running");
  const { argv, env } = login;
  // Fixed for the dialog's life: a new bridge would remount the terminal and
  // restart the login under the user (an auth refetch hands a new `auth`).
  const [bridge] = useState(() => (shellHost ? new RunBridge(shellHost, argv, env) : undefined));

  function handleExit(exitCode: number) {
    if (exitCode !== 0) {
      setState("failed");
      return;
    }
    setState("finishing");
    // A failed POST is not worth stopping for: the login itself worked, and
    // the next successful turn clears the signed-out state anyway.
    void routerClient
      .markSignedIn(auth.account)
      .catch(() => undefined)
      .then(onSignedIn);
  }

  function tryAgain() {
    setState("running");
    setAttempt((n) => n + 1);
  }

  return (
    <>
      {bridge ? (
        <>
          <p className={styles.description}>
            Finish in the browser window it opens. If it asks for a code, paste it here.
          </p>
          <div className={styles.terminal}>
            <TerminalView key={attempt} bridge={bridge} onExit={handleExit} />
          </div>
          {state === "failed" && (
            <p className={styles.failed} role="status">
              Sign-in didn't finish
            </p>
          )}
        </>
      ) : (
        <>
          <p className={styles.description}>Run this in a terminal, then retry your message.</p>
          <CopyCommand command={commandLine(argv, env)} />
        </>
      )}
      <div className={styles.actions}>
        <Button variant="ghost" onClick={onClose}>
          {bridge ? "Cancel" : "Close"}
        </Button>
        {bridge && state === "failed" && (
          <Button variant="primary" onClick={tryAgain}>
            Try again
          </Button>
        )}
      </div>
    </>
  );
}

/** The login command on one line with a Copy button. */
export function CopyCommand({ command }: { command: string }) {
  const [copied, setCopied] = useState(false);

  function copyCommand() {
    void navigator.clipboard?.writeText(command).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    });
  }

  return (
    <div className={styles.command}>
      <code>{command}</code>
      <button type="button" className={styles.copy} onClick={copyCommand}>
        {copied ? "Copied" : "Copy"}
      </button>
    </div>
  );
}
