# Signing back in when an agent's login expires

**Status:** Done on `auth-signin` (2026-10-22): claude-code, codex and hermes.
**Driver:** Drew's claude login expired mid-session. Getting back in meant opening the
shell dock, starting `claude`, typing `/login`, finishing in the browser, then resending.
It worked, but nothing in mads helped.

## Decisions (Drew, 2026-10-22)

- **Forward flow only.** mads reacts to a send that definitely failed for auth. It does
  not probe login status ahead of time: `claude auth status` reports `loggedIn: true` from
  stored credentials, so it can't be trusted to catch a dead refresh token.
- **Account scope.** Login state belongs to the login a session runs on, not to the
  session or to the provider. The key is `provider.AccountStatus.Account`, the same one
  that shares plan limits (claude-code: `claude-code:<config dir>`).
- **Sign in shows only on a failed message**, in a session whose send failed, and only
  on its latest send (where Retry is): earlier auth failures read "Not delivered". Account
  scope decides when it clears: signing in from any session clears every session on that
  login.
- **After signing in:** the agent restarts and the failed message goes again on its own
  (Drew, 2026-12-05, replacing "a toast and Retry, no automatic resend"). See
  [Restart and resend after signing in](#restart-and-resend-after-signing-in).

## What the user sees

1. A send fails for auth. Where "Not delivered" was, the message now says
   **Signed out of Claude**, with the harness's reason in the tooltip and a **Sign in**
   button.
2. Sign in opens a dialog with a small terminal running the provider's login command
   (`claude auth login`). The CLI opens the browser itself. A code-paste flow works because
   it is a real pty.
3. The command exits 0: the dialog closes, the agent restarts, the toast shows, and the
   failed message is sent again. Failed messages in other sessions on that login go back
   to "Not delivered" with Retry (Retry still only on a session's latest send, as
   today). A non-zero exit keeps the dialog open: "Sign-in didn't finish" plus Try again.
4. Without Electron (a browser preview) the dialog shows the command to copy instead.

## Flow

```
provider adapter ──EventError{ErrorKind:"auth"}──▶ session runner
   (transcript rows: Message.ErrorKind="auth")        │ PUT /accounts/auth/failed
                                                      ▼
                                              Data Service: account_auth table
                                              appends account.auth_changed on a flip
                                                      │
   UI ◀── GET /sessions/{id}/auth (Router) ◀──────────┘
   UI ── runs login pty (shell host "run") ── exit 0 ──▶ POST /accounts/signed-in (Router → Data)
   runner ── successful turn ──▶ PUT /accounts/auth/ok (clears it from any session)
```

### Provider layer (`providers/provider`)

- `ErrorKindAuth = "auth"`. `Event.ErrorKind` on `EventError` and `Message.ErrorKind` on
  an `IsError` agent row. Empty means unclassified. Only definite auth failures are tagged.
- Optional `Authenticator` interface: `LoginCommand(account string) (LoginCommand, bool)`,
  where `LoginCommand{Argv []string; Env []string}`. Argv[0] is an absolute binary path
  (`binlocate`). Env holds only the overrides that select the login (`CLAUDE_CONFIG_DIR`),
  and only when the account's dir isn't the default. Setting `CLAUDE_CONFIG_DIR` to the
  default path changes which keychain entry claude uses.
- The live auth `EventError` carries `Account` (`Event.Account.Account`) when the adapter
  knows it.

**claude-code:** an assistant line with `"error":"authentication_failed"` (stream and
transcript, `is_api_error_message`/`isApiErrorMessage` true) is an auth failure. Captured
2026-10-22 with an empty `CLAUDE_CONFIG_DIR`: an assistant line "Not logged in · Please run
/login" with `error: authentication_failed`, then `result` with `is_error: true`,
`terminal_reason: api_error`. Expired login reads "Failed to authenticate: OAuth session
expired and could not be refreshed" or "Login expired · Please run /login". Login command:
`claude auth login`.

**codex:** a failed turn (`turn/completed` status `failed`) whose `codexErrorInfo` is
`"unauthorized"`, or a variant carrying `httpStatusCode` 401, or `"other"` with codex's own
"unexpected status 401 …" message, is an auth failure. 403 is not: it can be policy.
Captured 2026-10-22 with a scratch `CODEX_HOME`: an expired login fails with
`unauthorized` ("Your access token could not be refreshed. Please log out and sign in
again."); no login at all retries on `responseStreamDisconnected {httpStatusCode: 401}`,
then fails with `other` and "unexpected status 401 Unauthorized: …". Both get as far as the
turn: initialize and `thread/start` succeed signed out. Stored, a failed turn has no item;
its error lives on the turn (`thread/turns/list`), so the transcript adds an `IsError` agent
row after the turn's items, classified the same way. The account is
`codex:<$CODEX_HOME, else ~/.codex>`. Login command: `codex login`, with `CODEX_HOME` only
for a non-default home.

**hermes:** hermes never fails a prompt on the ACP wire: a refused turn resolves
`end_turn`, with hermes's own sentence ("Nous Portal rejected your sign-in … Sign in
again: `hermes portal`") as the reply. What it keeps is the failed-turn row it writes to
`state.db` first: `display_kind` `failed_turn`, `display_metadata {error, error_surface}`.
A row whose `error_surface.layer` is `auth` and whose error starts "HTTP 401: " is an auth
failure. hermes's auth layer takes 403s too; they are not: the one real failure in Drew's
store (2026-10-20) is "HTTP 403: unauthorized: not licensed to use Copilot". At a turn end
that spent no tokens, the session reads that row and emits the auth `EventError` the wire
never carried; the stored row gets the same `ErrorKind`. ACP's reserved `-32000` is tagged
auth in `acprpc` for any ACP harness (hermes never sends it). The account is
`hermes:<$HERMES_HOME, else ~/.hermes>`, but one home pools credentials for several
inference providers, so the login command re-signs the provider whose refusal signed the
home out: the newest 401 auth row in its `state.db`. Only an OAuth provider gets one:
`hermes auth add <provider> --type oauth` (nous, anthropic, openai-codex, …), with
`HERMES_HOME` only for a non-default home. Not `hermes portal`: that is the same login
plus onboarding (model pick, Tool Gateway). A refused API key needs a new key, not a
sign-in (copilot's may come from `gh` itself), so there Sign in stays hidden; the failure
is still tracked. The command is withheld if launching `hermes` in that home would start
its dependency install.

### Refused at start

A harness may refuse a signed-out login before any turn (antigravity answers
`session/new` with `-32000`), so no auth `EventError` and no error row ever come. The
adapter returns `provider.ErrSignInRequired` from Start, and the send that woke the
session becomes the failed message instead:

- The runner signs the login out (below) and the session child exits with
  `childsock.ExitSignInRequired` (3), not 1. Nothing is listening yet to answer otherwise.
- The Router reads that status as `provider.ErrSignInRequired` again (`child.Spawn`):
  the waking send answers 502 `{code: "sign_in_required", retryable: true}` instead of
  `spawn_failed`, and the exit is no `session.crashed` (no "Crashed", no notification).
  Over the mesh the host's answer is relayed unchanged.
- The UI puts that send in the stream as a failed message classified auth (a
  `failedSend` row: `failed`, `failedKind: "auth"`), so `SendDelivery` shows "Signed out
  of {provider}" with Sign in and Retry, a Retry refused again folds into the next one,
  and `latestAuthFailure` resends it after signing in. Live only, like a send the stream
  reported unsaved. A send with attachments keeps today's toast and composer text: Retry
  resends text alone.
- Creating a session whose first start is refused keeps it, as another provider's would
  start signed out and fail its first turn. `POST /sessions` answers 201 with the record
  asleep (`activity: inactive`, empty `addr`) instead of rolling it back; any other failed
  spawn still rolls back. The child's exit already put the record to sleep, which also ends
  the provisioning strip. The launchpad (or `/new`) then sends the opening message as usual,
  its wake is refused the same way, and it becomes the failed message above, with Sign in
  and the resend after it. `POST /retros/{id}/follow-up-session` keeps its session the
  same way, with the follow-up tasks linked to it.

### Session runner

- On an auth `EventError`: `PUT /accounts/auth/failed {account, provider, session_id, at}`.
  The account comes from the event, else the last `EventAccount.Account` the runner saw,
  else the provider's `DefaultAccount()`.
- On a turn end that reports real token usage (the API answered, so auth works):
  `PUT /accounts/auth/ok {account, at}`. The store only touches a row that is signed out, so
  this is a cheap no-op almost every time.

### Data Service

- Table `account_auth(account PK, provider, failed_at, failed_session, signed_in_at)`.
  Signed out means `failed_at > signed_in_at`.
- `PUT /accounts/auth/failed` upserts. `PUT /accounts/auth/ok` updates an existing
  signed-out row only. `GET /accounts/auth` lists the rows.
- Appends the global event `account.auth_changed {account, provider, signed_out}` only when
  signed-out flips.

### Router

- `GET /sessions/{id}/auth` →
  `{provider, account, signed_out, failed_at?, signed_in_at?, login?: {argv, env}}`.
  The session's account is `billing.account`, else the account of a row whose
  `failed_session` is this session, else the provider's `DefaultAccount()`.
- `POST /accounts/signed-in {account}` → `PUT /accounts/auth/ok`.

### UI

- `TranscriptMessage.error_kind`. `collapseFailedSends` carries `errorKind` on `Delivery`
  and on `FailedAttempt`.
- `useSessionAuth(sessionId)`: fetches `/sessions/{id}/auth` and refetches on
  `account.auth_changed`.
- `SendDelivery`: an auth failure on a signed-out account → "Signed out of {provider}" and
  Sign in. Otherwise unchanged.
- `SignInDialog`: a `TerminalView` over a bridge on the shell host's new `run` request (a
  command pty: argv and env, never listed among the dock's shells, never kept alive after
  exit).
  Since signin-forward, only for a provider without a headless sign-in
  (`SessionAuth.sign_in`, docs/SIGNIN-ANYWHERE-DESIGN.md); claude-code and codex sign in
  headless on the session's host.
- Failed-attempt lines read "failed at 10:42". The message's own hover stamp sat on the
  same row and made two times look like one (Drew's screenshot, 2026-10-22).

### Remote sessions (mesh)

A session on another device (docs/MESH-MODE-DESIGN.md) runs on its host's login, and
`POST /accounts/signed-in` is Deny over the mesh. Today its Sign in opens
`RemoteSignInDialog`: "Sign in to {provider} on {host}", a line saying the login is on
that device (sign in there; the message is sent again once you have), and the host's
command to copy. No
terminal runs here and nothing is marked signed in from here. `useSessionAuth` hears
`account.auth_changed` on the host's peer lane (`subscribeToEvents({ peer })`, reading
after `peerEventsReady`), so a sign-in done on the host closes the dialog with the usual
"Signed in to {provider}" toast. For claude-code and codex this dialog is replaced by
the headless sign-in (docs/SIGNIN-ANYWHERE-DESIGN.md), the same dialog locally and
remotely; it stays for a provider without one (hermes).

## Restart and resend after signing in

**Why.** A harness that stays running keeps the expired login after a sign-in.
claude-code 2.1.285 caches its keychain read for 30 s (`if(Date.now()-r.cachedAt<n8n)`,
`n8n=30000`), so a Retry right after signing in hit the same process and failed again,
and the account read signed out again. Seen 2026-12-05 ("Android to iOS port"):
sign-in at 03:00:35, sends failing at +4 s and +11 s, a send working at +24 s, the
same claude process throughout. A page reload changed nothing. Only time passing did.

**What happens.** When a sign-in started from a session finishes (the login dialog's
exit 0, the headless flow's `signed_in`, or a remote host's login flipping back),
`ConversationTab` (`restartAfterSignIn`):

1. Restarts the agent as Restart agent does (`POST /sessions/{id}/bounce`, then a
   stream reattach), so the harness reads the new login. Not mid-turn (that would
   kill the turn), and not while the session sleeps (no process; a send wakes a fresh one).
2. Shows "Signed in to {provider}".
3. Resends the failed message, as Retry would (same text, folding into it), **only
   when all of these hold:**
   - it is the session's **latest** send (the one Sign in was offered on),
   - that send **failed for auth** (its error row's `error_kind` is `auth`;
     `latestAuthFailure` in `failedSends.ts`),
   - it is the session the sign-in was started from,
   - no turn is running,
   - the restart, when one was due, succeeded.

**What doesn't resend.** An earlier failed send; a latest send that failed any other way
(network, credits, a send the stream reported unsaved); failed sends in other sessions on
the same login (they keep Retry, and their harnesses may still hold the old login for up
to 30 s); anything after a failed restart. A failed restart says so in a toast ("…
restarting the agent failed (reason). Retry may fail for another 30 seconds.") and leaves
Retry. Over the mesh, a restart needs the Control grant (`POST /sessions/{id}/bounce`),
so a device with only Chat gets that toast.

## Known edges

- **Router and Electron on different machines:** the login runs in the window's machine,
  using the Router's binary path. Not supported; mads runs both locally today.
- **A custom-env session whose very first turn fails** has no `billing.account` yet.
  `failed_session` covers it.
- **Hermes** pools credentials per inference provider inside one `HERMES_HOME`. One
  account key covers them all: signing in to one provider clears the home, and a turn
  answered by another provider clears it too. `hermes auth add` for a pooled OAuth
  provider other than nous adds a fresh credential beside the refused one rather than
  replacing it (hermes's own advice for a refused grant).
