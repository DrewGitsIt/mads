# Signing in to an agent from any device

**Status:** Built on signin-forward (reviewed by Drew 2026-12-01; as-built notes at the
end). C (a remote session's Sign in says the login is on its host) shipped in 10fb74bc; it
stays only for a remote session whose provider has no `SignInFlow` (hermes).
**Date:** 2026-12-01. **Driver:** Drew's claude login expired on one meshed device while
he was on another. Today the only fix is to sign in at the host's keyboard or over SSH.

## Decisions (Drew, 2026-12-01)

- **The same experience everywhere.** Signing in looks and works the same whether the
  signed-out login is on this device or on a meshed one. The local terminal dialog is
  replaced too; it stays only as the fallback for a provider with no browser flow.
- **The mechanism is the provider's; the routing is mads's.** Each provider says how its
  CLI signs in (which command, how its URL and codes come out, how a pasted code goes in).
  Running the command on the host, carrying the URL to the user's browser, carrying a
  callback back, and the dialog are one mads layer, the same for every provider.
- **Both claude-code and codex in the first version.** Hermes keeps today's behaviour
  until its CLI is checked (below).
- **Chat access is enough** to sign a meshed device's login back in.

## What the CLIs do (spike, 2026-12-01: claude 2.1.285, codex-cli 0.154.0)

Run with throwaway config dirs; no sign-in was completed.

| | claude | codex |
|---|---|---|
| Browser | runs `$BROWSER <url>` if set, else `open`/`xdg-open` on PATH | macOS: the launch service directly (ignores `$BROWSER`); Linux: `$BROWSER`, then xdg-open |
| URL handed to the browser | `redirect_uri=http://localhost:<random port>/callback`, PKCE S256 + state | `http://localhost:1455/auth/callback` (fixed port) |
| Listener | `127.0.0.1` only, path `/callback`, no Host check | `127.0.0.1:1455` only, path `/auth/callback`, no Host check |
| Printed | `If the browser didn't open, visit: <manual URL>` (redirect to platform.claude.com) then `Paste code here if prompted > ` | the URL on stderr |
| Paste fallback | stdin line `code#state`, works without a TTY | none |
| Device code | none | `codex login --device-auth`: prints `https://auth.openai.com/codex/device` and a code valid 15 min; no listener, no browser |
| Exit | 0 on success, 1 on failure; under a pty may not exit after a failure | 0 / 1 |
| Timeout | none | none |
| Failure page | the same success page (302) even when the exchange failed | "Codex Sign-in Error" |

Consequences: run without a pty; mads enforces its own deadline; the dialog reports the
CLI's exit, never what the browser showed.

## Provider layer (`providers/provider`)

`Authenticator` grows a second, optional interface. A provider that implements it gets
the new flow; one that doesn't keeps `LoginCommand` and the terminal (locally) or C's
notice (remotely).

```go
// SignInFlow is a provider whose login a mads host can run headless and finish in a
// browser on any device (docs/SIGNIN-ANYWHERE-DESIGN.md).
type SignInFlow interface {
    // SignIn is the command for one login (AccountStatus.Account) and how to read it.
    SignIn(account string) (SignIn, bool)
}

type SignIn struct {
    Argv []string // Argv[0] absolute, as LoginCommand
    Env  []string // only the login-selecting overrides, as LoginCommand
    // Watch reads one chunk of the CLI's stdout/stderr, or one URL the mads browser
    // helper received, and returns what it found. Called in order, never concurrently.
    Watch func(src Source, chunk string) []Prompt
    // Paste formats a code the user pasted for the CLI's stdin ("" = no paste flow).
    Paste func(code string) (line string, ok bool)
}

type Source int // Stdout, Stderr, Browser

type Prompt struct {
    Kind     PromptKind // OpenURL, ShowCode, AskCode
    URL      string     // OpenURL / ShowCode: the page to open
    Code     string     // ShowCode: the code to type there
    Loopback *Loopback  // OpenURL whose redirect comes back to the CLI
}

type Loopback struct{ Port int; Path string } // from the URL's redirect_uri
```

- **claude-code:** `claude auth login`. `Browser` URLs → `OpenURL` with `Loopback` parsed
  from `redirect_uri` (must be `http://localhost|127.0.0.1:<port>/callback`). The printed
  manual URL → kept as the fallback `OpenURL` + `AskCode`. `Paste` → `code#state` as
  given (the page shows it in that form).
- **codex:** `codex login --device-auth` → `ShowCode` (URL + code). Chosen over its
  loopback flow because port 1455 is fixed (clashes), macOS ignores `$BROWSER` (so the
  host would open a browser on its own screen), and it works on a headless host and from
  the phone. One extra step for the user: type the shown code on OpenAI's page.
- **hermes:** no `SignInFlow` until its CLI (`hermes auth add <p> --type oauth`) gets the
  same spike.

The `Watch` functions are pure and table-tested against captured output from each CLI
version; a CLI whose output no longer parses yields no prompt, and the dialog falls back
(below) instead of hanging.

## The sign-in runner (host Router, `services/router/internal/signin`)

One runner per Router. A sign-in is the CLI process plus its state:

```
starting → waiting (prompts known) → finishing (CLI exited 0) → signed_in
                                   ↘ failed (exit ≠ 0) | timed_out | cancelled
```

- **Start.** `exec` with pipes (no pty), the provider's Env on top of the Router's, plus
  `BROWSER=<helper>` where the helper is a per-sign-in script under
  `$MADS_HOME/run/signin/<id>/` that writes its argument to a pipe the runner reads
  (`Source: Browser`). `PATH` gets the same helper as `open`/`xdg-open` first, for a CLI
  that ignores `$BROWSER` on Linux. On macOS, codex's device flow needs neither.
- **One at a time per login.** A second start for the same account answers 409 with who
  holds it ("A sign-in is in progress from {device}"), unless it's from the same starter,
  which replaces it (kills the old CLI).
- **Deadline:** 2 minutes from start, then the CLI is killed: `timed_out` (Drew: short
  for safety, and a retry is one click). Longer than a normal browser sign-in needs; a
  codex device code outlives it (15 min), so the code dies with the CLI.
  Also killed on cancel, on the starter's grant dropping below Chat, and on Router stop.
- **Exit 0:** the runner marks the login signed in itself (the Data Service call
  `POST /accounts/signed-in` makes today) → `account.auth_changed` → every viewer,
  including over peer lanes. No device ever calls `/accounts/signed-in` over the mesh;
  it stays Deny.
- **Exit ≠ 0:** `failed`, with the last stderr line as the reason.

## Wire (host Router; local and, via the Mesh Service, remote)

All routes are session-scoped, so the existing per-session routing sends them to the
session's host with no new mesh plumbing. Classified **Chat** in the mesh route table.

| Route | Does |
|---|---|
| `POST /sessions/{id}/auth/sign-in` | Start for the session's login. `201 {sign_in}`; 409 as above; 404 when the provider has no `SignInFlow`. |
| `GET /sessions/{id}/auth/sign-in/{sid}?after=<v>` | State: `{id, state, version, prompts[], reason?, expires_at}`. Long-polls up to 25 s for a version after `v`. |
| `POST /sessions/{id}/auth/sign-in/{sid}/code` | `{code}` → `Paste` → one line on stdin. 400 when the flow has no paste. |
| `POST /sessions/{id}/auth/sign-in/{sid}/callback` | `{path, query}`: the forwarded loopback request (below). |
| `DELETE /sessions/{id}/auth/sign-in/{sid}` | Cancel. |

- **Bound to the starter.** A sign-in records who started it: the device fingerprint
  the Mesh Service stamps on relayed requests, or "this device" for the install token.
  Every other caller gets 404 for its routes. `sid` is 128 random bits.
- **Not in the event log.** Prompts (URLs with state, device codes) live only in the
  runner's memory and in these responses. A device code in the durable log would let
  anyone who reads the log sign the host into their own account.
- **Long-poll, not SSE:** a sign-in is a short, modal moment; a long-poll is one request
  at a time, relays like any other, and adds nothing to the window's connection budget
  between polls.

## The callback forward

Only for a remote session whose prompt has a `Loopback`.

**Viewer side, this device's Router** (local-only route, Deny over the mesh):
`POST /sign-in-forwards {peer, session_id, sign_in_id, port, path}`.
- Listens on `127.0.0.1:<port>` and `[::1]:<port>` (the redirect says `localhost`; a
  browser may try either). Either bind failing with "in use" → `409 port_in_use`, and the
  dialog uses the paste fallback.
- Accepts exactly one `GET <path>?<query>` (query ≤ 8 KiB). Anything else (another path,
  method, a second request) gets 404 and changes nothing.
- Forwards it as `POST /sessions/{id}/auth/sign-in/{sid}/callback {path, query}` to the
  host (routed by session id, so the host's grant and starter binding apply), and writes
  the host's answer back to the browser.
- Closes after that one request, on the sign-in ending (it watches the same state), or
  after the 2-minute deadline.

**Host side, the runner:** forwards to `http://127.0.0.1:<port><path>?<query>` only when
- the sign-in is `waiting` and its CLI is still running;
- `port` and `path` equal the `Loopback` parsed from that CLI's own browser URL;
- it's the first callback for this sign-in.

It sends a bare GET (`Host: localhost:<port>`, no cookies, no auth headers), follows no
redirects, and returns `{status, location?, content_type, body ≤ 64 KiB}`. It is never a
general way to reach the host's localhost: the port, path and moment all come from the
CLI mads itself started.

## The dialog (same for local and remote)

`SignInDialog` drops the terminal (kept only for a provider without `SignInFlow`, local).

1. **Starting…** (start request in flight).
2. **OpenURL:** the browser opens (Electron `links.open`; `window.open` in a browser
   window). "Finish signing in to Claude in your browser." with *Open again* and *Copy
   link*. Remote with a `Loopback`: the forward is set up first, then the browser opens.
3. **ShowCode:** "Enter this code on OpenAI's page: `XXXX-XXXXX`" with *Copy code* and
   *Open page*; the page opens on the first click so the code is copied first.
4. **AskCode** (fallback): a code field, shown when the forward can't listen, when no
   `Loopback` URL was captured within 5 s, from the phone app, or by *Paste a code
   instead*. Opens the manual URL.
5. **Done:** `signed_in` (or `account.auth_changed` flipping the login) closes it with
   "Signed in to Claude". **Failed / timed out:** the reason and *Try again*. Closing
   the dialog cancels the sign-in.

A provider without `SignInFlow` on a remote session keeps C's notice.

## Threats (checklist)

| Threat | Answer |
|---|---|
| A device uses the callback forward to reach arbitrary host-local services | Only the port and path from the URL of a CLI mads started, only while it runs, once. |
| Another device hijacks or reads someone's sign-in | Starter binding; random `sid`; prompts never in the event log. |
| A meshed device signs the host into a different account | Possible for any device with Chat (Drew's choice). The host's device activity log records each sign-in start and finish with the device's name. |
| A stuck CLI holds a login hostage | 2-minute deadline; one per login; cancel on close. |
| The browser shows success but the sign-in failed (claude) | The dialog trusts the CLI's exit only. |
| Something on the viewer squats the port first | It would receive the code and state but not the PKCE verifier, which never leaves the CLI; the user sees the forward fail (409) and the paste fallback. |
| A changed CLI prints something new | `Watch` yields nothing; the dialog falls back to paste after 5 s (claude) or shows the failure (codex), never hangs. |

## Tests

- **Provider `Watch`:** golden output captured from each CLI version, including the TTY
  colour/OSC-8 variants.
- **Runner (Go, `-race`):** fake CLIs (a small Go test binary) that act like claude
  (random-port listener, `BROWSER`, stdin paste) and codex (device code); every state,
  the deadline, cancel, single-flight, starter binding, refusal of a wrong port, path,
  second callback or callback after exit.
- **Forward:** v4 and v6 listeners, port in use, one request only, closes on end.
- **e2e (two stacks):** the fake provider gains a `SignInFlow` backed by the fake CLI;
  the full journey on a local and on a remote session (sign in, forward, toast), the
  paste fallback with the port held, cancel, and a second device getting 404.
- **Manual, once per CLI version:** a real sign-in from one device on another device's
  session, done by Drew.

## Settled in review (Drew, 2026-12-01)

- **Deadline:** 2 minutes, not 10.
- **Codex:** device code everywhere, so the dialog is identical locally and remotely.
- **A second start from another device:** 409 naming the holder; the same starter replaces
  its own.

## As built (signin-forward, 2026-12-01)

Where the build differs from, or settles what, the design above left open:

- **The callback carries the port.** `POST .../callback` takes `{port, path, query}`: the
  viewer names the port it listened on, and the runner refuses any port or path but its
  own CLI's loopback. Narrower than `{path, query}`, never wider.
- **`POST /sign-in-forwards` takes no `peer`.** The callback is routed by session id, as
  designed, so the field had no use. Before listening, the forward reads the sign-in
  (routed the same way) and refuses (409 `no_loopback`) unless it is waiting on exactly
  that port and path. Its listener also wants a loopback `Host` (`localhost`, `127.0.0.1`,
  `[::1]` at that port), against DNS rebinding. A machine with no IPv6 loopback listens
  on 127.0.0.1 alone (a browser can't try `::1` there either); "in use" on either is 409.
- **The viewer reaches the host in process.** The forward calls the Router's own stack
  below the front door (mesh routing included) as the install token's holder, so its
  requests carry the same device stamp as the dialog's and pass the same starter binding.
- **Watch sees lines.** The runner hands `Watch` one line at a time (split on `\n` or
  `\r`; a last unterminated line at EOF). Prompt kinds are `open_url`, `show_code`,
  `ask_code` on the wire. claude's manual URL yields an `open_url` without a loopback and
  an `ask_code` carrying the same URL (the page the paste field opens).
- **The CLI output in the Watch tests is reconstructed, not captured.** This build may not
  run the real `claude auth login` or `codex login`; the table tests use text shaped on the
  spike's notes (claude 2.1.285's messages and URLs, codex 0.154.0's device prompt in
  colour), plus TTY colour and OSC 8 variants and unparseable output. The manual check
  (a real sign-in per CLI version) is what confirms them.
- **409 names the holder** as `{code: "sign_in_in_progress", holder, holder_is_host}`;
  the dialog says "A sign-in is in progress from {device}" (or "on {host}"). A relayed
  request that names no device is refused (403): no starter can be bound to it.
- **Grant drops** are seen on `device.grant_changed` and `device.unpaired` (the Router
  follows the log). A tailnet capability lowering a device's effective level writes no
  event, so that case ends at the 2-minute deadline instead.
- **Device activity:** a paired device's start and end are `session.device_sign_in
  {provider, state}`, written as the device (its actor); never a prompt. This device's own
  sign-ins aren't recorded.
- **Exit 0** goes `finishing` → `signed_in` even if the Data Service call fails (logged):
  the login itself worked, as the terminal dialog already decided. A cancel while
  finishing is ignored. An ended sign-in stays readable for 5 minutes. The CLI runs in its
  helper directory, its own process group.
- **The dialog:** a remote session's title is "Sign in to {provider} on {host}". ShowCode
  reads "Enter this code at {the page's host}:" rather than naming OpenAI, so it fits any
  provider; *Copy code* opens the page on the first copy. A paste the provider can't use
  (claude: not `code#state`) is 400 `bad_code`, shown under the field.
- **Test seams:** `providers/fake/signincli` stands in for both CLIs; the Router's
  `-fake-sign-in-cli` gives the fake provider a `SignInFlow` over it (claude-code's Watch
  and Paste), and the fake's built-in prompt `authfail` fails a turn for auth on
  `fake:default`. The e2e suite's two stacks share one loopback, where the host CLI holds
  the port, so a `mesh_loopback` build reads `MADS_TEST_SIGNIN_FORWARD_SHIFT` to move the
  viewer's listener off it; a production build has no such knob.
- **Hardening (review round):** the forward takes its one request only when it carries
  both `code` and `state` (a stray hit doesn't use it up), and serves the host CLI's answer
  as inert text (`text/plain`, `Content-Security-Policy: sandbox`, `nosniff`, `Location`
  only on a 3xx), closing gracefully so a large answer arrives whole. The CLI's
  environment is scrubbed of mads tokens; whatever it leaves in its process group is
  killed when it exits; a Router's start sweeps leftover helper dirs; a device's start
  and end are recorded in order. A callback the CLI doesn't answer is 502 `no_answer`,
  never the URL (it holds the code and state). The dialog's paste fallback, once shown,
  stays; a forward set up after the dialog closed never opens the browser.
- **Only a signed-out login starts a sign-in** (Drew, after review). `POST .../sign-in`
  answers 409 `not_signed_out` unless the session's login reads signed out in
  `account_auth` (a failed send reported, nothing working since); a login with no row
  counts as signed in. Otherwise any device that may chat could switch a healthy login to
  another account. The UI only offers Sign in after a failed send; now the host holds to
  the same. Checked at start only: a running sign-in, and its starter's replacement while
  the login stays signed out, carry on. The dialog says "{provider} on {host} is already
  signed in." and closing it reads the login again.
- **An OAuth denial is forwarded too.** The forward's one request is a redirect carrying
  `state` and either `code` or `error` (the user refused on the provider's page), so the
  CLI hears the denial at once and fails, rather than the dialog waiting out the deadline.
