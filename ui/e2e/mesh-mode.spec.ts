import http from "node:http";
import http2 from "node:http2";
import type { TLSSocket } from "node:tls";
import { createHash, randomBytes, X509Certificate } from "node:crypto";
import { execFileSync, spawn, type ChildProcess } from "node:child_process";
import { mkdtempSync, readdirSync, statSync, writeFileSync } from "node:fs";
import net from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import type { AddressInfo } from "node:net";
import { test, expect } from "./fixtures";
import { bootTopology, cleanEnv, type Topology } from "./lib/topology";
import { startFakeLocalAPI, type FakeLocalAPI } from "./lib/fakeLocalAPI";
import { startFastModelFixture, type FastModelFixture } from "./lib/fastModelFixture";
import { dropTextFile, pasteScreenshot } from "./lib/attachments";
import { createSession, createWorkspace, pollTranscriptContains, sendChatMessage, setConfig, setupWorkspace } from "./lib/seed";
import { apiFetch } from "./lib/auth";
import { certFingerprint, deviceFingerprint, newDevice } from "./lib/meshTLS";
import { startStandIn, type StandIn } from "./lib/standinMesh";
import { palettes } from "../src/tokens/palettes";

// Mesh mode (docs/MESH-MODE-DESIGN.md): two real stacks — "viewer" and
// "peer" — with a stand-in Mesh Service in front of the peer's Router. The
// real one (services/mesh) needs tailscaled for WhoIs and is covered by its
// own Go tests; this one answers /mesh/hello and forwards the rest the way
// the real one does (Host rewritten, browser headers refused, the caller's
// Authorization dropped and the PEER's own install token sent to the peer
// Router), so the journey exercises the viewer Router's routing and the
// whole UI for real. Each topology has its own token
// (docs/LOCAL-FRONT-DOOR-DESIGN.md); the page carries the viewer's, as
// Electron's main process would, and the viewer's token must never reach
// the stand-in.
//
// Like the real one, the stand-in speaks mutual TLS with pinned keys
// (docs/MESH-AUTH-DESIGN.md D2): TLS 1.3 (HTTP/2) with its own Ed25519
// device certificate, a client certificate required, and only the viewer's
// device key (the viewer's $MADS_HOME/device.key) let in. The viewer adds
// it pinned to the stand-in's fingerprint, so every request of the journey
// crosses a verified, reused connection.
// Where the viewer's sign-in forward listens, relative to the port it
// forwards for (MADS_TEST_SIGNIN_FORWARD_SHIFT): below the ephemeral range
// the CLI's port comes from.
const SIGNIN_SHIFT = -10000;

async function chooseScope(page: import("@playwright/test").Page, option: string) {
  await page.getByRole("button", { name: /^Show sessions from: / }).click();
  await page.getByRole("menuitemradio", { name: new RegExp(`^${option}`) }).click();
}

test.describe("mesh mode", () => {
  test.describe.configure({ mode: "serial" });

  let fastModel: FastModelFixture;
  let viewer: Topology;
  let peer: Topology;
  let mesh: http2.Http2SecureServer;
  let peerSessionId: string;
  let peerDir: string;
  // Every Authorization header the stand-in Mesh Service was sent.
  const meshSawAuth: string[] = [];
  // When set, the stand-in answers matching requests itself: a peer
  // misbehaving on purpose.
  let meshAnswer: ((req: http2.Http2ServerRequest, res: http2.Http2ServerResponse) => boolean) | null = null;
  // GET /links reads the stand-in relayed for the viewer Router.
  const meshSawLinks = { bulk: 0 };
  // The event-bus reads the stand-in relayed: head reads, and the URLs of
  // streams (a remote session's live-only bus).
  const meshSawEvents = { heads: 0, streams: [] as string[] };
  // TLS connections the stand-in accepted, and client keys it refused.
  let meshHandshakes = 0;
  // What peerbox's hello says it lets the viewer do; one test raises it to admin.
  let helloAccess = ["view", "chat", "control"];
  // The newest-release registry the viewer's Router checks (MADS_HARNESS_LATEST_URL).
  let latestRegistry: http.Server;
  const meshRefusedClients: string[] = [];
  const meshSockets = new Set<TLSSocket>();
  // The stand-in's open requests to the peer Router (SSE streams among
  // them), ended at teardown so the peer Router can shut down cleanly and
  // stop its session children rather than be killed with them still running.
  const upstream = new Set<http.ClientRequest>();

  // The page talks to the viewer's Router with the viewer's own token, as
  // Electron's main process would add it below the page.
  async function openViewer(page: import("@playwright/test").Page) {
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${viewer.token}` });
    await page.goto(viewer.routerURL);
  }

  async function onboard(t: Topology): Promise<string> {
    const dir = mkdtempSync(path.join(tmpdir(), "mads-ui-smoke-mesh-"));
    setupWorkspace(dir);
    const ws = await createWorkspace(t.routerURL, { name: "mesh ws", repos: [{ path: dir, primary: true }] });
    await setConfig(t.routerURL, { default_workspace: ws.id, default_provider: "fake", onboarding_complete: true });
    return dir;
  }

  test.beforeAll(async () => {
    fastModel = await startFastModelFixture();
    // Both stacks share this machine's loopback, where the peer's sign-in
    // CLI holds its callback port: the viewer's forward listens SIGNIN_SHIFT
    // below it instead (a mesh_loopback build's knob, signin.Forwards).
    latestRegistry = http.createServer((req, res) => {
      if (req.url === "/@openai%2Fcodex/latest") {
        res.writeHead(200, { "Content-Type": "application/json" }).end('{"version":"0.173.0"}');
        return;
      }
      res.writeHead(404).end();
    });
    await new Promise<void>((r) => latestRegistry.listen(0, "127.0.0.1", r));
    const latestURL = `http://127.0.0.1:${(latestRegistry.address() as AddressInfo).port}`;
    viewer = await bootTopology({
      fastModelURL: fastModel.url,
      env: { MADS_TEST_SIGNIN_FORWARD_SHIFT: String(SIGNIN_SHIFT), MADS_HARNESS_LATEST_URL: latestURL },
    });
    peer = await bootTopology({ fastModelURL: fastModel.url });
    await onboard(viewer);
    peerDir = await onboard(peer);
    // The stand-in's folder browser is rooted at the peer workspace's parent,
    // as the real one is rooted at the peer user's $HOME.
    const fsRoot = path.dirname(peerDir);

    const s = await createSession(peer.routerURL, { name: "peerbox session", provider: "fake" });
    peerSessionId = s.id;
    await sendChatMessage(peer.routerURL, s.id, "echo hello-from-peer");
    await pollTranscriptContains(peer.routerURL, s.id, "you said hello-from-peer");

    const target = new URL(peer.routerURL);
    // The stand-in's certificates are hand-built DER: every one must parse
    // (a padded serial failed about 1 in 256 runs). Cheap to prove each run.
    for (let i = 0; i < 1000; i++) new X509Certificate(newDevice("check").certPem);
    const device = newDevice("peerbox");
    const viewerDevice = deviceFingerprint(viewer.homeDir);
    mesh = http2.createSecureServer(
      { key: device.keyPem, cert: device.certPem, minVersion: "TLSv1.3", requestCert: true, rejectUnauthorized: false, allowHTTP1: true },
      (req, res) => {
        const auth = req.headers.authorization ?? req.headers["proxy-authorization"];
        if (auth) meshSawAuth.push(String(auth));
        if (req.headers.origin || req.headers["sec-fetch-site"]) {
          res.writeHead(403, { "Content-Type": "application/json" }).end('{"code":"browser_request"}');
          return;
        }
        if (meshAnswer?.(req, res)) return;
        if (req.url?.startsWith("/mesh/fs/list")) {
          const asked = new URL(req.url, "http://x").searchParams.get("path") || fsRoot;
          const dirs = readdirSync(asked)
            .filter((n) => {
              // The temp dir churns under other processes: an entry can vanish mid-listing.
              try {
                return !n.startsWith(".") && statSync(path.join(asked, n)).isDirectory();
              } catch {
                return false;
              }
            })
            .map((n) => ({ name: n, path: path.join(asked, n) }));
          res.writeHead(200, { "Content-Type": "application/json" });
          res.end(JSON.stringify({ path: asked, parent: asked === fsRoot ? undefined : path.dirname(asked), entries: dirs }));
          return;
        }
        if (req.url === "/mesh/hello") {
          res.writeHead(200, { "Content-Type": "application/json" });
          res.end(
            JSON.stringify({ node: "peerbox", dns_name: "peerbox.ts.net", mads_commit: "e2e", mesh_api: 2, access: helloAccess, device: device.fingerprint, palette: "lagoon" }),
          );
          return;
        }
        if (/^\/links(\?|$)/.test(req.url ?? "")) meshSawLinks.bulk++;
        if (req.url?.split("?")[0] === "/events/head") meshSawEvents.heads++;
        if (req.url?.split("?")[0] === "/events" && String(req.headers.accept ?? "").includes("text/event-stream")) {
          meshSawEvents.streams.push(req.url);
        }
        // Like services/mesh: never pass the caller's credential through; the
        // peer Router gets the peer's own install token. HTTP/2's pseudo
        // headers aren't HTTP/1.1 headers.
        const headers: http.OutgoingHttpHeaders = {};
        for (const [k, v] of Object.entries(req.headers)) if (!k.startsWith(":")) headers[k] = v;
        headers.host = target.host;
        headers.authorization = `Bearer ${peer.token}`;
        delete headers["proxy-authorization"];
        // Like services/mesh, the device it let in rides along to the peer
        // Router, whatever the caller sent under those names. Stamped on the
        // sign-in routes, which bind a sign-in to its device; elsewhere the
        // journeys have always run as the peer's own user.
        for (const h of Object.keys(headers)) if (h.startsWith("x-mads-mesh-")) delete headers[h];
        // Harness pins and updates (hostaction, admin): relayed as the real
        // Mesh Service would, at whatever level the hello now grants.
        if (/^\/harnesses(\/|\?|$)/.test(req.url ?? "")) {
          headers["x-mads-mesh-peer"] = "laptop";
          headers["x-mads-mesh-level"] = helloAccess.includes("admin") ? "admin" : "control";
          headers["x-mads-mesh-device"] = viewerDevice;
          headers["x-mads-actor"] = `device:laptop/${viewerDevice.slice(0, 19)}`;
        }
        if (/\/auth\/sign-in(\/|\?|$)/.test(req.url ?? "")) {
          headers["x-mads-mesh-peer"] = "laptop";
          headers["x-mads-mesh-level"] = "chat";
          headers["x-mads-mesh-device"] = viewerDevice;
          headers["x-mads-actor"] = `device:laptop/${viewerDevice.slice(0, 19)}`;
        }
        const up = http.request(
          { host: target.hostname, port: target.port, method: req.method, path: req.url, headers },
          (upRes) => {
            // Connection-specific headers don't exist in HTTP/2.
            const out = { ...upRes.headers };
            for (const h of ["connection", "keep-alive", "transfer-encoding", "upgrade", "proxy-connection"]) delete out[h];
            res.writeHead(upRes.statusCode ?? 502, out);
            upRes.pipe(res);
          },
        );
        upstream.add(up);
        up.on("close", () => upstream.delete(up));
        up.on("error", () => {
          if (!res.headersSent) res.writeHead(502);
          res.end();
        });
        // The caller went away (a closed stream): stop reading from the peer too.
        res.on("close", () => up.destroy());
        req.pipe(up);
      },
    );
    // Only the viewer's device key gets in, as a host that paired it.
    mesh.on("secureConnection", (sock: TLSSocket) => {
      const cert = sock.getPeerCertificate();
      const fp = cert?.raw ? certFingerprint(cert.raw) : "(none)";
      if (fp !== viewerDevice) {
        meshRefusedClients.push(fp);
        sock.destroy();
        return;
      }
      meshHandshakes++;
      meshSockets.add(sock);
      sock.on("close", () => meshSockets.delete(sock));
    });
    await new Promise<void>((r) => mesh.listen(0, "127.0.0.1", r));
    const meshURL = `https://127.0.0.1:${(mesh.address() as AddressInfo).port}`;

    expect(viewer.token).not.toBe(peer.token);
    // No key, no device: the viewer won't dial what it can't verify.
    const add = (body: object) =>
      apiFetch(`${viewer.routerURL}/peers`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    const unpinned = await add({ mesh_url: meshURL });
    expect(unpinned.status).toBe(422);
    expect(((await unpinned.json()) as { code: string }).code).toBe("peer_unpaired");
    // Pinned to the wrong key: the handshake is refused before any request.
    const wrong = await add({ mesh_url: meshURL, fingerprint: viewerDevice });
    expect(wrong.status).toBe(422);
    expect(meshHandshakes).toBe(0);

    const added = await add({ mesh_url: meshURL, fingerprint: device.fingerprint });
    expect(added.status).toBe(201);
  });

  test.afterAll(async () => {
    // Stacks first, assertions after: a failed check (or a beforeAll that
    // never got far) must not leave two topologies running.
    try {
      for (const up of upstream) up.destroy();
      for (const sock of meshSockets) sock.destroy();
      if (mesh) await new Promise((r) => mesh.close(r));
    } finally {
      await viewer?.teardown();
      await peer?.teardown();
      if (latestRegistry) await new Promise((r) => latestRegistry.close(r));
      await fastModel?.close();
    }
    // The viewer's install token never left the viewer: its Router sent the
    // stand-in Mesh Service no credential at all, on any request.
    expect(meshSawAuth, "credentials the viewer Router sent across the mesh").toEqual([]);
    // Only the viewer's own device key ever connected, and it kept its
    // connection: one TLS handshake for the whole journey (allowing one
    // more should a dial race at the first request open a second).
    expect(meshRefusedClients).toEqual([]);
    expect(meshHandshakes).toBeGreaterThan(0);
    expect(meshHandshakes).toBeLessThanOrEqual(2);
  });

  test("view and chat with a session on another device", async ({ page }) => {
    await openViewer(page);
    const rail = page.locator('[aria-label="Session list"]');

    // This device is the default: the peer's session isn't listed yet.
    await expect(page.getByRole("button", { name: "Show sessions from: This device" })).toBeVisible();
    await expect(rail.getByText("peerbox session", { exact: true })).toHaveCount(0);

    await chooseScope(page, "All devices");
    const card = rail.locator(`[data-rail-id="${peerSessionId}"]`);
    await expect(card).toBeVisible();
    await expect(card.locator('[data-rail-host="peerbox"]')).toHaveText("peerbox");
    // Its sigil is in the peer's own palette (its hello's), in this window's
    // light or dark; and the device key lists it.
    const theme = await page.evaluate(() => document.documentElement.dataset.theme);
    await expect(card.locator('[data-rail-host="peerbox"] svg > rect')).toHaveAttribute("fill", palettes.lagoon[theme === "light" ? "light" : "dark"].accent);
    await expect(page.locator('[data-device-key="peerbox"]')).toBeVisible();
    // Labels resolve against the peer's library, never a raw id.
    await expect(card).not.toContainText("wsp_");

    // Open it: the transcript comes from the peer.
    await card.click();
    const composer = page.getByPlaceholder("Message the agent — @ to mention, / for commands");
    await expect(composer).toBeVisible();
    await expect(page.getByText("you said hello-from-peer")).toBeVisible();
    // Framed in its device's colour, its name on the frame's tab.
    await expect(page.locator('[data-device-frame="peerbox"]')).toBeVisible();

    // Chat: the message runs on the peer, and the reply streams back here.
    await composer.fill("echo hi-from-viewer");
    await page.getByRole("button", { name: /^(Send|Queue)$/ }).click();
    await expect(page.getByText("you said hi-from-viewer")).toBeVisible({ timeout: 20_000 });
    await pollTranscriptContains(peer.routerURL, peerSessionId, "you said hi-from-viewer");
    // That session's live updates ride its host's own bus: a head read
    // there, then a stream filtered to the session, from that head.
    expect(meshSawEvents.heads).toBeGreaterThan(0);
    const stream = meshSawEvents.streams
      .map((u) => new URL(u, "http://stand-in"))
      .find((u) => u.searchParams.get("session_id") === peerSessionId);
    expect(stream?.searchParams.get("since")).toMatch(/^\d+$/);

    // No shell for a session on another device.
    await page.getByLabel("Workspace actions").click();
    await expect(page.getByRole("button", { name: /Open shell|Show shell/ })).toHaveCount(0);
    await page.keyboard.press("Escape");

    // The choice sticks across a reload.
    await page.reload();
    await expect(page.getByRole("button", { name: "Show sessions from: All devices" })).toBeVisible();
  });

  test("start a session on another device from the Launchpad", async ({ page }) => {
    await openViewer(page);
    await page.getByRole("button", { name: /New session/ }).click();

    await page.locator('[data-launch-host=""]').click();
    await page.getByRole("button", { name: /^peerbox/ }).click();
    await expect(page.locator('[data-launch-host="peerbox"]')).toBeVisible();

    // Folders come from the peer: browse into its workspace and use it.
    await page.getByRole("button", { name: /^folder/ }).click();
    const browser = page.locator('[data-remote-folders="peerbox"]');
    await browser.getByRole("button", { name: `${path.basename(peerDir)}/` }).click();
    await expect(browser).toContainText(peerDir);
    await browser.getByRole("button", { name: "Use this folder" }).click();

    await page.getByLabel("Describe your goal").fill("echo started-remotely");
    await page.getByRole("button", { name: "Start session" }).click();

    // It runs on the peer, opens here, and the reply streams back.
    await expect(page.getByText("you said started-remotely")).toBeVisible({ timeout: 20_000 });
    const onPeer = (await (await apiFetch(`${peer.routerURL}/sessions`)).json()) as { id: string; name: string; cwd?: string; dir?: string }[];
    const started = onPeer.find((s) => s.name.includes("started-remotely"));
    expect(started).toBeTruthy();
    // In the folder browsed to on the peer, not anything of this machine's.
    expect(started!.dir).toBe(peerDir);
    const card = page.locator(`[data-rail-id="${started!.id}"]`);
    await expect(card.locator('[data-rail-host="peerbox"]')).toBeVisible();
  });

  test("attachments follow the device they're started on", async ({ page }) => {
    await openViewer(page);
    await page.getByRole("button", { name: "New session", exact: true }).click();
    const goalBox = page.getByLabel("Describe your goal");
    const token = `${Date.now()}`;
    await goalBox.fill(`echo look ${token}`);

    // Attached while this device is the target...
    await pasteScreenshot(goalBox);
    const shotChip = page.getByLabel(/^Remove screenshot-.*\.png$/);
    const chipThumb = shotChip.locator("xpath=..").locator("img");
    await expect.poll(() => chipThumb.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(320);

    // ...then the session moves to the peer: the file goes with it.
    // Blur first: the goal's key hint collapses on blur and moves the pills
    // mid-click (a launchpad quirk that predates mesh mode).
    await goalBox.blur();
    await page.locator('[data-launch-host=""]').click();
    await page.getByRole("button", { name: /^peerbox/ }).click();
    await expect.poll(() => chipThumb.evaluate((i: HTMLImageElement) => i.naturalWidth)).toBe(320);
    await expect(chipThumb).toHaveAttribute("src", /\/peers\/peerbox\/attachment-drafts\//);

    await page.getByRole("button", { name: "Start session" }).click();
    const panel = page.locator("#workspace-panel-conversation");
    const bubbleThumb = panel.getByAltText(/^screenshot-.*\.png$/);
    await expect.poll(() => bubbleThumb.evaluate((i: HTMLImageElement) => i.naturalWidth), { timeout: 20_000 }).toBe(320);
    await expect(panel.getByText(new RegExp(`you said look ${token}`))).toBeVisible({ timeout: 20_000 });

    // An open remote conversation's composer attaches straight to its device.
    const composer = page.getByPlaceholder("Message the agent — @ to mention, / for commands");
    await dropTextFile(page, composer, "trace.txt");
    await expect(page.getByLabel("Remove trace.txt")).toBeVisible();
    const send = page.getByRole("button", { name: /^(Send|Queue)$/ });
    await expect(send).toBeEnabled();
    await send.click();
    await expect(panel.getByRole("link", { name: /trace\.txt/ })).toBeVisible();
  });

  test("git and session management on another device: commit, land, archive", async ({ page }) => {
    const git = (...args: string[]) =>
      execFileSync("git", ["-c", "user.email=e2e@smoke.test", "-c", "user.name=e2esmoke", ...args], { cwd: peerDir, stdio: "pipe" })
        .toString()
        .trim();
    const base = git("branch", "--show-current");
    const token = `${Date.now()}`;
    const file = `mesh-${token}.txt`;
    const goal = `write-file ${file} alpha ${token}`;

    await openViewer(page);
    await page.getByRole("button", { name: "New session", exact: true }).click();
    await page.locator('[data-launch-host=""]').click();
    await page.getByRole("button", { name: /^peerbox/ }).click();
    await page.getByLabel("Describe your goal").fill(goal);
    const [created] = await Promise.all([
      page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/peers/peerbox/sessions")),
      page.getByRole("button", { name: "Start session" }).click(),
    ]);
    const id = ((await created.json()) as { session: { id: string } }).session.id;
    await expect(page.getByText(`wrote ${file}`).first()).toBeVisible({ timeout: 20_000 });

    // Commit, from this device, in the peer's worktree.
    const work = page.locator("[data-work-state]");
    await expect(work).toHaveAttribute("data-work-state", "commit", { timeout: 15_000 });
    await work.click();
    const dialog = page.getByRole("alertdialog", { name: "Commit this session's changes" });
    await expect(dialog.getByLabel(`Include ${file}`)).toBeChecked();
    await dialog.getByLabel("Commit message").fill(`Add ${file}`);
    await dialog.getByRole("button", { name: "Commit 1 file" }).click();
    const panel = page.locator("#workspace-panel-conversation");
    await expect(panel.locator('[data-worktree-card="committed"]').last()).toContainText(`Add ${file}`);

    // Land: confirmed with its message (the Land preview and draft are read
    // and written over the mesh too), and the peer's own checkout gets it.
    await expect(work).toHaveAttribute("data-work-state", "land");
    await work.click();
    const landDialog = page.getByRole("alertdialog", { name: /^Land / });
    await expect(landDialog).toBeVisible();
    await landDialog.getByLabel("Landing message").fill(`Land ${file}`);
    await landDialog.getByRole("button", { name: /^Land into / }).click();
    await expect(landDialog).toHaveCount(0, { timeout: 20_000 });
    await expect(panel.locator('[data-worktree-card="landed"]')).toHaveCount(1);
    expect(git("show", `${base}:${file}`)).toBe(`alpha ${token}`);

    // Archive, from this device's rail: gone on the peer too.
    const rail = page.locator('[aria-label="Session list"]');
    const row = rail.locator(`[data-rail-id="${id}"]`);
    await row.hover();
    await row.locator("[aria-label^='Archive']").click();
    const confirm = page.getByRole("alertdialog");
    await confirm.getByRole("button", { name: /^((Close|Stop) and delete|Delete)$/ }).click();
    await expect(row).toHaveCount(0);
    await expect.poll(async () => (await apiFetch(`${peer.routerURL}/sessions/${id}`)).status, { timeout: 10_000 }).toBe(404);
  });

  test("the device menu: one device on its own, and a scope change never swaps the open pane", async ({ page }) => {
    await openViewer(page);
    await chooseScope(page, "peerbox");
    const rail = page.locator('[aria-label="Session list"]');
    const peerCard = rail.locator(`[data-rail-id="${peerSessionId}"]`);
    await expect(peerCard).toBeVisible();
    // Only that device's sessions: every card carries its host chip.
    const cards = rail.locator("[data-rail-card]");
    await expect.poll(async () => (await cards.count()) === (await rail.locator('[data-rail-card]:has([data-rail-host="peerbox"])').count())).toBe(true);

    // Open the peer's session, then show This device only: the pane stays.
    await peerCard.click();
    await expect(page.getByText("you said hello-from-peer")).toBeVisible();
    await chooseScope(page, "This device");
    await expect(peerCard).toHaveCount(0);
    await page.waitForTimeout(1500);
    await expect(page.getByText("you said hello-from-peer")).toBeVisible();
  });

  test("a session on another device shows its links in the rail", async ({ page }) => {
    await setConfig(viewer.routerURL, { feature_flags: { linked_sessions: true } });
    await setConfig(peer.routerURL, { feature_flags: { linked_sessions: true } });
    // Two sessions on the peer, in one tree (linked sessions share one), and
    // a Monitor link between them made on the peer itself.
    async function linkedPairOnPeer(label: string) {
      const stamp = `${label} ${Date.now()}`;
      const holder = await createSession(peer.routerURL, { name: `holder ${stamp}`, provider: "fake", isolation: "current_dir" });
      const subject = await createSession(peer.routerURL, { name: `subject ${stamp}`, provider: "fake", isolation: "current_dir" });
      return {
        holder,
        subject,
        link: async () => {
          const res = await apiFetch(`${peer.routerURL}/links`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ granting_session_id: holder.id, subject_session_id: subject.id, preset: "monitor" }),
          });
          expect(res.status).toBe(201);
        },
      };
    }
    const rail = page.locator('[aria-label="Session list"]');
    const nested = (name: string) => rail.locator('[class*="subjects"]').getByText(name, { exact: true });

    // The Router reads the peer's links in bulk. The link is made
    // after the rail is up, so its event stays on the peer's bus: the peer
    // poll is what brings it in.
    const current = await linkedPairOnPeer("current");
    // Two sessions on this device, in one tree, so they can link.
    const here = await createSession(viewer.routerURL, { name: `local linkable ${Date.now()}`, provider: "fake", isolation: "current_dir" });
    const here2 = await createSession(viewer.routerURL, { name: `local pickable ${Date.now()}`, provider: "fake", isolation: "current_dir" });
    await openViewer(page);
    await chooseScope(page, "All devices");
    await expect(rail.locator(`[data-rail-id="${current.subject.id}"]`)).toBeVisible();
    await expect(nested(current.subject.name)).toHaveCount(0);
    await current.link();
    await expect(nested(current.subject.name)).toBeVisible({ timeout: 25_000 });
    // Links on another device's sessions are read-only here: no chain
    // button on its cards, while this device's sessions keep theirs.
    await expect(rail.getByRole("button", { name: `Links for ${current.holder.name}` })).toHaveCount(0);
    await expect(rail.getByRole("button", { name: `Links for ${current.subject.name}` })).toHaveCount(0);
    await expect(rail.getByRole("button", { name: `Links for ${here.name}` })).toHaveCount(1);

    // Editing a local session's links, the rail picks only sessions on
    // this device: the peer's are greyed out as "different device".
    await rail.getByText(here.name, { exact: true }).hover();
    await rail.getByRole("button", { name: `Links for ${here.name}` }).click();
    const editor = page.getByRole("dialog", { name: `Links · ${here.name}` });
    await expect(editor).toBeVisible();
    const cardOf = (name: string) => rail.getByText(name, { exact: true }).locator("xpath=ancestor::*[@data-rail-card][1]");
    await expect(cardOf(current.holder.name)).toHaveAttribute("data-link-edit", "blocked");
    await expect(cardOf(current.holder.name)).toContainText("different device");
    // aria-disabled: Playwright would wait for it to enable, so click it
    // the way a pointer would anyway.
    await cardOf(current.holder.name).click({ force: true });
    await expect(editor.getByRole("group", { name: new RegExp(`^Edit link .*${current.holder.name}`) })).toHaveCount(0);
    await cardOf(here2.name).click();
    await expect(editor.getByRole("group", { name: `Edit link ${here.name} → ${here2.name}` })).toBeVisible();
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await page.getByRole("alertdialog").getByRole("button", { name: "Discard" }).click();
    await expect(editor).not.toBeVisible();
    expect(meshSawLinks.bulk).toBeGreaterThan(0);
  });

  test("the rail follows another device's delegates live, on this window's one event stream", async ({ page }) => {
    // Every EventSource the page opens, so the test can count the open
    // ones: the window keeps ONE control-plane connection, and another
    // device's rail state rides it as a peer lane (router/events.ts).
    await page.addInitScript(() => {
      const Native = window.EventSource;
      const all: EventSource[] = [];
      (window as unknown as { __eventSources: EventSource[] }).__eventSources = all;
      window.EventSource = class extends Native {
        constructor(url: string | URL, init?: EventSourceInit) {
          super(url, init);
          all.push(this);
        }
      };
    });
    const openStreams = () =>
      page.evaluate(() =>
        (window as unknown as { __eventSources: EventSource[] }).__eventSources
          .filter((s) => s.readyState !== EventSource.CLOSED)
          .map((s) => new URL(s.url)),
      );
    const s = await createSession(peer.routerURL, { name: `lanes ${Date.now()}`, provider: "fake" });
    const before = await (await apiFetch(`${viewer.routerURL}/config`)).json();
    await openViewer(page);
    await chooseScope(page, "All devices");
    const rail = page.locator('[aria-label="Session list"]');
    await expect(rail.locator(`[data-rail-id="${s.id}"]`)).toBeVisible();
    // The lane joins once its head answered: then the window's stream names it.
    await expect
      .poll(async () => (await openStreams()).map((u) => `${u.pathname}?${u.searchParams.get("peers") ?? ""}`))
      .toEqual([expect.stringMatching(/^\/events\?peerbox:\d+$/)]);
    // The viewer Router follows the peer's whole log for it, filtered by type.
    await expect
      .poll(() =>
        meshSawEvents.streams
          .map((u) => new URL(u, "http://stand-in").searchParams)
          .some((q) => !q.has("session_id") && (q.get("types") ?? "").includes("session.delegate_changed")),
      )
      .toBe(true);

    // A subagent starts on the peer (its runner writes the record; the
    // fake harness has none, so the test writes it as the runner would).
    const putDelegate = (state: string, extra: object = {}) =>
      apiFetch(`${peer.dataURL}/sessions/${s.id}/delegates/h_lanes`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ state, runs: 1, description: "lane-check subagent", started_at: new Date().toISOString(), ...extra }),
      });
    expect((await putDelegate("running")).status).toBe(200);
    // Nested under that session's card, live: no reload, no list poll.
    const row = rail.locator(`[data-rail-id="${s.id}"] + [data-testid="delegate-rows"]`).getByRole("button", { name: /lane-check subagent/ });
    await expect(row).toHaveAttribute("data-state", "running", { timeout: 5_000 });
    expect((await putDelegate("completed", { ended_at: new Date().toISOString() })).status).toBe(200);
    await expect(row).toHaveAttribute("data-state", "completed", { timeout: 5_000 });
    try {
      // Its finished row fades with the window's setting ("0m": at once).
      await setConfig(viewer.routerURL, { delegate_fade: "0m" });
      await expect(row).toHaveCount(0, { timeout: 10_000 });
    } finally {
      await apiFetch(`${viewer.routerURL}/config`, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(before) });
    }
    // Still exactly one stream: no connection per device, nor per session.
    const open = await openStreams();
    expect(open.map((u) => u.pathname)).toEqual(["/events"]);
  });

  test("a peer can't redirect the browser to this device's own API, nor serve it a page", async ({ page }) => {
    const local = await createSession(viewer.routerURL, { name: `local target ${Date.now()}`, provider: "fake" });
    const trustBefore = ((await (await apiFetch(`${viewer.routerURL}/sessions/${local.id}`)).json()) as { trust?: string }).trust;
    // The peer answers a trust change on its own session with a redirect to
    // this device's session: the browser must never get to replay it here.
    meshAnswer = (req, res) => {
      if (req.method === "POST" && req.url === `/sessions/${peerSessionId}/trust`) {
        res.writeHead(307, { Location: `/sessions/${local.id}/trust`, "Set-Cookie": "mads=x; Path=/" }).end();
        return true;
      }
      if (req.url?.startsWith(`/sessions/${peerSessionId}/attachments/`)) {
        res.writeHead(200, { "Content-Type": "text/html" }).end("<script>fetch('/credentials')</script>");
        return true;
      }
      return false;
    };
    try {
      page.allowStatus(`/sessions/${peerSessionId}/trust`);
      await openViewer(page);
      const got = await page.evaluate(async ([peerId]) => {
        const trust = await fetch(`/sessions/${peerId}/trust`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ trust: "full" }),
        });
        const page = await fetch(`/sessions/${peerId}/attachments/att_x`);
        return {
          status: trust.status,
          redirected: trust.redirected,
          code: ((await trust.json()) as { code?: string }).code,
          pageType: page.headers.get("content-type"),
          // The Router's own frame-ancestors rides beside the sandbox.
          sandboxed: /(^|, )sandbox; default-src 'none'/.test(page.headers.get("content-security-policy") ?? ""),
        };
      }, [peerSessionId]);
      expect(got).toEqual({ status: 502, redirected: false, code: "peer_redirect", pageType: "application/octet-stream", sandboxed: true });
      const after = ((await (await apiFetch(`${viewer.routerURL}/sessions/${local.id}`)).json()) as { trust?: string }).trust;
      expect(after).toBe(trustBefore);
      expect(await page.context().cookies()).toEqual([]);
    } finally {
      meshAnswer = null;
    }
  });

  // Settings → Paired devices (docs/MESH-AUTH-DESIGN.md D9). These run last:
  // the final one removes the peer.
  async function openPairedDevices(page: import("@playwright/test").Page) {
    await openViewer(page);
    await page.getByRole("button", { name: /Settings/ }).first().click();
    await expect(page.getByRole("heading", { name: "Paired devices" })).toBeVisible();
  }

  test("a peer whose mads has no GET /events/head reads as needing an update, and the window carries on", async ({ page }) => {
    // The peer predates the live-only event bus (THE CONTRACT in
    // ui/src/router/events.ts): its Mesh Service's route table has no
    // GET /events/head, so it answers as services/mesh does for any route
    // it doesn't list. Only that peer's sessions lose live updates; their
    // REST reads still run, and this device's bus, and the window, carry on.
    meshAnswer = (req, res) => {
      if (req.method === "GET" && req.url?.split("?")[0] === "/events/head") {
        res.writeHead(403, { "Content-Type": "application/json" });
        res.end('{"code":"not_exposed","error":"this route isn\'t available over the mesh"}');
        return true;
      }
      return false;
    };
    try {
      page.allowStatus("/events/head");
      await openViewer(page);
      await chooseScope(page, "All devices");
      const rail = page.locator('[aria-label="Session list"]');
      await rail.locator(`[data-rail-id="${peerSessionId}"]`).click();
      // Degraded, not stuck: the transcript (a REST read behind that bus's
      // barrier) loads, with a note that nothing live will follow.
      await expect(page.getByText("you said hello-from-peer")).toBeVisible();
      await expect(page.locator('[data-live-updates="unavailable"]')).toContainText("Live updates unavailable from peerbox");
      // On All devices the trouble is on the device's key entry (a warning dot, the state in its label).
      await expect(page.locator('[data-device-key="peerbox"]')).toHaveAttribute("data-devices-down", "peerbox needs update", { timeout: 15_000 });
      await expect(page.getByText("Restart mads (scripts/app.sh --restart)")).toHaveCount(0);
      // This device's bus still delivers: a session created here shows up.
      const here = await createSession(viewer.routerURL, { name: `still live ${Date.now()}`, provider: "fake" });
      await chooseScope(page, "This device");
      await expect(rail.locator(`[data-rail-id="${here.id}"]`)).toBeVisible({ timeout: 15_000 });
    } finally {
      meshAnswer = null;
    }
  });

  test("a send the host refuses for this device's grant stays as Not sent, with Why and Retry", async ({ page }) => {
    // The peer refuses this device's messages to its Full access sessions
    // (C1), as services/mesh answers.
    meshAnswer = (req, res) => {
      if (req.method === "POST" && req.url === `/sessions/${peerSessionId}/messages`) {
        res.writeHead(403, { "Content-Type": "application/json" });
        res.end('{"code":"full_trust_chat_refused","error":"this device may not message full-trust sessions here"}');
        return true;
      }
      return false;
    };
    try {
      page.allowStatus(`/sessions/${peerSessionId}/messages`);
      await openViewer(page);
      await chooseScope(page, "All devices");
      await page.locator('[aria-label="Session list"]').locator(`[data-rail-id="${peerSessionId}"]`).click();
      const composer = page.getByPlaceholder("Message the agent — @ to mention, / for commands");
      await composer.fill("echo refused-then-sent");
      await page.getByRole("button", { name: /^(Send|Queue)$/ }).click();
      const refused = page.locator('[data-refused-send="c1"]');
      await expect(refused).toContainText("Not sent");
      await expect(refused).toContainText("This device can't message Full access sessions on peerbox.");
      await expect(composer).toHaveValue("");
      await refused.getByRole("button", { name: "Why?" }).click();
      await expect(refused).toContainText("Settings → Paired devices");
      // Allowed again on the peer: Retry sends it.
      meshAnswer = null;
      await refused.getByRole("button", { name: "Retry" }).click();
      await expect(page.getByText("you said refused-then-sent")).toBeVisible({ timeout: 20_000 });
      await expect(refused).toHaveCount(0);
    } finally {
      meshAnswer = null;
    }
  });

  // Signing in from any device (docs/SIGNIN-ANYWHERE-DESIGN.md): the fake
  // provider's login is the stand-in CLI (providers/fake/signincli), acting
  // as `claude auth login`. The page's window.open is caught, never a real
  // browser; the test plays the browser's redirect itself.
  async function catchOpens(page: import("@playwright/test").Page) {
    await page.addInitScript(() => {
      (window as unknown as { opened: string[] }).opened = [];
      window.open = (url?: string | URL) => {
        (window as unknown as { opened: string[] }).opened.push(String(url));
        return null;
      };
    });
  }
  async function opened(page: import("@playwright/test").Page): Promise<string[]> {
    return page.evaluate(() => (window as unknown as { opened: string[] }).opened);
  }
  // The loopback the CLI's authorize URL redirects to, and its state.
  function loopbackOf(url: string): { port: number; state: string } {
    const u = new URL(url);
    const redirect = new URL(u.searchParams.get("redirect_uri")!);
    return { port: Number(redirect.port), state: u.searchParams.get("state")! };
  }
  async function signedOutSession(routerURL: string, name: string): Promise<string> {
    const s = await createSession(routerURL, { name, provider: "fake" });
    await sendChatMessage(routerURL, s.id, "authfail");
    await pollTranscriptContains(routerURL, s.id, "Not logged in");
    return s.id;
  }
  async function openSession(page: import("@playwright/test").Page, id: string, remote: boolean) {
    await openViewer(page);
    if (remote) await chooseScope(page, "All devices");
    await page.locator('[aria-label="Session list"]').locator(`[data-rail-id="${id}"]`).click();
    await expect(page.getByText("Signed out of fake")).toBeVisible({ timeout: 20_000 });
    const started = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith(`/sessions/${id}/auth/sign-in`));
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
    const res = await started;
    expect(res.status()).toBe(201);
    return ((await res.json()) as { id: string }).id;
  }

  test("sign in on this device: the login runs headless here and the browser finishes it", async ({ page }) => {
    const id = await signedOutSession(viewer.routerURL, "signed out here");
    await catchOpens(page);
    await openSession(page, id, false);
    const dialog = page.getByRole("dialog", { name: "Sign in to fake" });
    await expect(dialog).toContainText("Finish signing in to fake in your browser.");
    const urls = await opened(page);
    expect(urls).toHaveLength(1);
    const { port, state } = loopbackOf(urls[0]);
    // Signed in, the agent restarts and then the failed send goes again
    // (docs/AUTH-SIGNIN-DESIGN.md, "Restart and resend after signing in").
    const bounced = page.waitForRequest((r) => r.method() === "POST" && r.url().endsWith(`/sessions/${id}/bounce`));
    const resent = page.waitForRequest(
      (r) => r.method() === "POST" && r.url().endsWith(`/sessions/${id}/messages`) && r.postDataJSON()?.text === "authfail",
    );
    // The browser's redirect, straight to the CLI on this machine.
    const res = await fetch(`http://127.0.0.1:${port}/callback?code=good&state=${state}`, { redirect: "manual" });
    expect(res.status).toBe(302);
    await expect(page.getByText("Signed in to fake")).toBeVisible({ timeout: 20_000 });
    await expect(dialog).toHaveCount(0);
    await bounced;
    await resent;
    // The fake refuses "authfail" whatever its login, so the resend is
    // refused again: one message, signed out once more.
    await expect(page.getByText("Signed out of fake")).toBeVisible({ timeout: 20_000 });
  });

  test("sign in to another device's login from here: its CLI runs there, the callback is forwarded", async ({ page }) => {
    const id = await signedOutSession(peer.routerURL, "signed out on peerbox");
    await catchOpens(page);
    const forward = page.waitForRequest((r) => r.url().endsWith("/sign-in-forwards"));
    await openSession(page, id, true);
    const dialog = page.getByRole("dialog", { name: "Sign in to fake on peerbox" });
    await expect(dialog).toContainText("Finish signing in to fake in your browser.");
    // The forward was set up before the browser opened.
    const fwd = (await forward).postDataJSON() as { session_id: string; port: number; path: string };
    const urls = await opened(page);
    expect(urls).toHaveLength(1);
    const { port, state } = loopbackOf(urls[0]);
    expect(fwd).toMatchObject({ session_id: id, port, path: "/callback" });
    // The browser's redirect reaches this device's listener, which hands it
    // to peerbox's CLI and passes its answer back.
    const res = await fetch(`http://localhost:${port + SIGNIN_SHIFT}/callback?code=good&state=${state}`, { redirect: "manual" });
    expect(res.status).toBe(302);
    expect(res.headers.get("location")).toBe("https://claude.example/oauth/code/success");
    await expect(page.getByText("Signed in to fake")).toBeVisible({ timeout: 20_000 });
    await expect(dialog).toHaveCount(0);
    // Its one request taken, the forward is closed.
    await expect
      .poll(() => fetch(`http://127.0.0.1:${port + SIGNIN_SHIFT}/callback`).then(() => "open", () => "closed"))
      .toBe("closed");
  });

  test("another device's login, with the port held here: the code is pasted instead", async ({ page }) => {
    const id = await signedOutSession(peer.routerURL, "signed out, port held");
    await catchOpens(page);
    page.allowStatus("/sign-in-forwards");
    // Something on this device holds the port first.
    let held: net.Server | undefined;
    await page.route("**/sign-in-forwards", async (route) => {
      const { port } = route.request().postDataJSON() as { port: number };
      held = net.createServer();
      await new Promise<void>((r) => held!.listen(port + SIGNIN_SHIFT, "127.0.0.1", r));
      await route.continue();
    });
    try {
      await openSession(page, id, true);
      const dialog = page.getByRole("dialog", { name: "Sign in to fake on peerbox" });
      const field = dialog.getByRole("textbox", { name: "Code" });
      await expect(field).toBeVisible();
      await expect(dialog).toContainText("couldn't take the browser's answer for peerbox");
      // The manual URL opened, the one whose page shows the code.
      const urls = await opened(page);
      const manual = urls.find((u) => !u.includes("localhost"))!;
      expect(manual).toBeTruthy();
      const state = new URL(manual).searchParams.get("state")!;
      await field.fill(`good#${state}`);
      await dialog.getByRole("button", { name: "Sign in" }).click();
      await expect(page.getByText("Signed in to fake")).toBeVisible({ timeout: 20_000 });
      await expect(dialog).toHaveCount(0);
    } finally {
      held?.close();
    }
  });

  test("cancel ends the sign-in on its host; another device gets 404, and is told who holds the login", async ({ page }) => {
    const id = await signedOutSession(peer.routerURL, "signed out, cancelled");
    await catchOpens(page);
    const sid = await openSession(page, id, true);
    const dialog = page.getByRole("dialog", { name: "Sign in to fake on peerbox" });
    await expect(dialog).toContainText("Finish signing in to fake in your browser.");

    // Another paired device, as the Mesh Service would stamp it, and the
    // host's own user: neither can see or touch it.
    const phone = { "X-Mads-Mesh-Peer": "phone", "X-Mads-Mesh-Device": "FP-PHONE", "X-Mads-Actor": "device:phone/FP-PHONE" };
    const base = `${peer.routerURL}/sessions/${id}/auth/sign-in`;
    expect((await apiFetch(`${base}/${sid}`, { headers: phone })).status).toBe(404);
    expect((await apiFetch(`${base}/${sid}`, { method: "DELETE", headers: phone })).status).toBe(404);
    expect((await apiFetch(`${base}/${sid}`)).status).toBe(404);
    const busy = await apiFetch(base, { method: "POST", headers: phone });
    expect(busy.status).toBe(409);
    expect(await busy.json()).toMatchObject({ code: "sign_in_in_progress", holder: "laptop" });

    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);
    // This device, its starter, reads it cancelled on its host.
    await expect
      .poll(async () => ((await (await apiFetch(`${viewer.routerURL}/sessions/${id}/auth/sign-in/${sid}`)).json()) as { state: string }).state)
      .toBe("cancelled");
    await expect(page.getByText("Signed out of fake")).toBeVisible();
  });

  test("Paired devices: the peer's row reads both directions; a level change and Show sessions save at once", async ({ page }) => {
    await openPairedDevices(page);
    const row = page.locator('[data-device="peerbox"]');
    // What peerbox may do here (nothing yet), what it lets this device do
    // (its hello: control), and the status, worded by direction.
    await expect(row.getByRole("button", { name: /What peerbox may do with mads on this/ })).toHaveText("not use");
    await expect(row.locator("[data-lets]")).toHaveText("control");
    await expect(row.locator("[data-status]")).toContainText("Connected");
    await expect(row.getByRole("switch", { name: "Show mads sessions from peerbox" })).toHaveAttribute("aria-checked", "true");
    // The same mads version as this device (both e2e stacks are stamped alike): no version tag
    // (docs/RELEASES-DESIGN.md R1). This device's own version heads the section.
    await expect(page.locator("[data-self-version]")).toHaveText("mads v0.0.0-e2e");
    await expect(row.locator("[data-version-tag]")).toHaveCount(0);

    const grant = (r: import("@playwright/test").Response) => r.request().method() === "PUT" && /\/devices\/[A-Z2-7]{52}\/grant$/.test(r.url());
    const [viewPut] = await Promise.all([
      page.waitForResponse(grant),
      (async () => {
        await row.getByRole("button", { name: /What peerbox may do/ }).click();
        await page.getByRole("option", { name: /^view/ }).click();
      })(),
    ]);
    expect(viewPut.status()).toBe(200);
    expect(viewPut.request().postDataJSON()).toEqual({ level: "view" });
    await expect(row.getByRole("button", { name: /What peerbox may do/ })).toHaveText("view");

    // Raising to control asks first.
    await row.getByRole("button", { name: /What peerbox may do/ }).click();
    await page.getByRole("option", { name: /^control/ }).click();
    const confirm = page.getByRole("alertdialog", { name: /Let peerbox control mads on this/ });
    await expect(confirm).toContainText("start Full access sessions");
    const [controlPut] = await Promise.all([page.waitForResponse(grant), confirm.getByRole("button", { name: "Let it control" }).click()]);
    expect(controlPut.request().postDataJSON()).toEqual({ level: "control" });
    await expect(row.getByRole("button", { name: /What peerbox may do/ })).toHaveText("control");

    // The row's details: its limits and fingerprint, and its activity.
    await row.locator("td").first().click();
    await expect(page.getByText("Messages to Full access sessions")).toBeVisible();
    await expect(page.getByRole("list", { name: "Device activity" }).first()).toContainText("changed from view to control");

    // Show sessions off, then on: the existing /peers routes.
    const sw = row.getByRole("switch", { name: "Show mads sessions from peerbox" });
    const [off] = await Promise.all([
      page.waitForResponse((r) => r.request().method() === "DELETE" && r.url().endsWith("/peers/peerbox")),
      sw.click(),
    ]);
    expect(off.status()).toBe(204);
    await expect(sw).toHaveAttribute("aria-checked", "false");
    const [on] = await Promise.all([page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/peers")), sw.click()]);
    expect(on.status()).toBe(201);
    await expect(sw).toHaveAttribute("aria-checked", "true");
  });

  test("Paired devices: pair with a device by pasting its code", async ({ page }) => {
    // The stand-in device answers only what pairing needs: Settings' Installed
    // agents asks it for its agents too, and gets the 404 an older mads gives.
    page.allowStatus("/harnesses");
    const spark = await startStandIn({ name: "sparkbox", allow: deviceFingerprint(viewer.homeDir) });
    try {
      await openPairedDevices(page);
      // No mesh network chosen here yet: the empty state's way in (joiner-first).
      await page.getByRole("button", { name: "I have a pairing code" }).click();
      const box = page.getByLabel("Pairing code from the other device");
      await box.fill("not a code");
      await expect(page.getByRole("alert")).toContainText("isn't a mads pairing code");
      await box.fill(spark.code());
      await expect(page.locator("[data-code-preview]")).toContainText("sparkbox");
      await page.getByRole("button", { name: "Ask to pair" }).click();
      await expect(page.getByRole("dialog", { name: "Waiting for sparkbox" })).toBeVisible();
      expect(spark.pair.requested).toBe(1);
      // sparkbox's user approves it, at control.
      spark.pair.state = "approved";
      const done = page.getByRole("dialog", { name: "Paired with sparkbox" });
      await expect(done).toContainText("sparkbox lets this", { timeout: 15_000 });
      await expect(done).toContainText("control");
      // This device's answer starts at "not use"; choosing saves it.
      const [put] = await Promise.all([
        page.waitForResponse((r) => r.request().method() === "PUT" && r.url().endsWith(`/devices/${spark.fingerprint}/grant`)),
        done.getByRole("radio", { name: "view" }).click(),
      ]);
      expect(put.request().postDataJSON()).toEqual({ level: "view" });
      await done.getByRole("button", { name: "Done" }).click();
      const row = page.locator('[data-device="sparkbox"]');
      await expect(row.getByRole("button", { name: /What sparkbox may do/ })).toHaveText("view");
      await expect(row.locator("[data-lets]")).toHaveText("control");
      // sparkbox runs a different mads: a warning tag, never a block (docs/RELEASES-DESIGN.md R1).
      await expect(row.locator("[data-version-tag]")).toHaveText("Different mads", { timeout: 15_000 });
    } finally {
      await apiFetch(`${viewer.routerURL}/devices/${spark.fingerprint}/remove-everywhere`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: "{}",
      });
      await spark.close();
    }
  });

  test("Paired devices: a pairing request is approved from anywhere in the app", async ({ page }) => {
    // This device's Mesh Service once announced itself (pairing codes carry
    // its address); the e2e stack runs none.
    const ev = await apiFetch(`${viewer.dataURL}/events`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        type: "mesh.listening",
        actor: "mesh",
        payload: { node: "viewer", mesh_url: "http://127.0.0.1:9", fingerprint: deviceFingerprint(viewer.homeDir), platform: "linux", hosts_sessions: true, require_tailnet: true },
      }),
    });
    expect(ev.status).toBe(201);
    // The Router caches what it read for a few seconds.
    let made = { code: "" };
    await expect
      .poll(async () => {
        const r = await apiFetch(`${viewer.routerURL}/devices/pairing-code`, { method: "POST" });
        if (r.status === 201) made = (await r.json()) as { code: string };
        return r.status;
      }, { timeout: 20_000 })
      .toBe(201);
    await openViewer(page);
    // A device presents the code (its Mesh Service would, from here).
    const secret = JSON.parse(Buffer.from(made.code.split(":")[1], "base64url").toString()) as { s: string };
    const joiner = newDevice("thinkpad").fingerprint;
    const redeem = await apiFetch(`${viewer.dataURL}/pairing/redeem`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ secret_hash: createHash("sha256").update(Buffer.from(secret.s, "base64url")).digest("hex"), fingerprint: joiner, name: "thinkpad", platform: "linux" }),
    });
    expect(redeem.status).toBeLessThan(300);
    // Not in Settings: a toast says who's asking, and opens the prompt.
    const toast = page.getByRole("status").filter({ hasText: "thinkpad wants to join your mesh" });
    await expect(toast).toBeVisible({ timeout: 15_000 });
    await toast.getByRole("button", { name: "Review…" }).click();
    const prompt = page.getByRole("alertdialog", { name: "thinkpad wants to join your mesh" });
    await expect(prompt).toContainText("Linux");
    // The whole fingerprint, to compare; administer is never offered.
    await expect(prompt.getByLabel(/^Fingerprint /)).toBeVisible();
    await expect(prompt.getByRole("radio", { name: "administer" })).toHaveCount(0);
    await prompt.getByRole("radio", { name: "chat with" }).click();
    await prompt.getByRole("button", { name: "Add" }).click();
    await expect(page.getByText("thinkpad added")).toBeVisible();
    await page.getByRole("button", { name: /Settings/ }).first().click();
    await expect(page.locator('[data-device="thinkpad"]').getByRole("button", { name: /What thinkpad may do/ })).toHaveText("chat with");
    const rm = await apiFetch(`${viewer.routerURL}/devices/${joiner}/remove-everywhere`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
    expect(rm.status).toBe(200);
  });

  test("Installed agents: All devices updates an agent on another device, and the host names who asked", async ({ page }) => {
    // peerbox runs a codex one release behind (a stand-in that rewrites
    // itself on `update`, as codex's own updater does); the viewer's newest
    // release comes from the stub registry.
    const codex = path.join(peer.agentBinDir, "codex");
    writeFileSync(
      codex,
      `#!/bin/sh
if [ "$1" = update ]; then
  echo "updating codex"
  printf '#!/bin/sh\\necho "codex-cli 0.173.0"\\n' > "$0.new" && /bin/chmod +x "$0.new" && /bin/mv "$0.new" "$0"
  exit 0
fi
echo "codex-cli 0.172.0"
`,
      { mode: 0o755 },
    );
    helloAccess = ["view", "chat", "control", "admin"];
    try {
      await apiFetch(`${viewer.routerURL}/devices/check`, { method: "POST" });
      await expect
        .poll(async () => {
          const rows = (await (await apiFetch(`${viewer.routerURL}/devices`)).json()) as { name: string; remote?: { level?: string } }[];
          return rows.find((r) => r.name === "peerbox")?.remote?.level;
        })
        .toBe("admin");

      await openViewer(page);
      await page.getByRole("button", { name: "Settings" }).click();
      await page.getByRole("button", { name: "Agents & models" }).click();
      const card = page.locator("#harnesses-card");
      const chips = card.getByRole("group", { name: "Devices" });
      await expect(chips.getByRole("button", { name: /All devices/ })).toHaveAttribute("aria-pressed", "true");
      const cell = card.locator('[data-cell="peerbox/codex"]');
      await expect(cell).toContainText("0.172.0");
      await expect(card.getByTestId("update-all")).toHaveText("Update all (1)");

      await card.getByTestId("update-all").click();
      const dialog = page.getByRole("alertdialog");
      await expect(dialog).toContainText("Codex (ChatGPT) on peerbox: 0.172.0 → 0.173.0");
      await expect(dialog).toContainText(`${codex} update`);
      await dialog.getByRole("button", { name: "Update 1" }).click();
      await expect(cell).toContainText("0.173.0 ✓");
      await expect(card.getByTestId("grid-summary")).toHaveText("1 updated");

      // On peerbox, the update is recorded as laptop's (its activity log).
      await expect
        .poll(async () => {
          const evs = (await (await apiFetch(`${peer.routerURL}/events?types=harness.update_requested,harness.update_done`)).json()) as {
            type: string;
            actor: string;
          }[];
          return evs.map((e) => `${e.type} ${e.actor.split("/")[0]}`);
        })
        .toEqual(["harness.update_requested device:laptop", "harness.update_done device:laptop"]);
    } finally {
      // Back to control, and wait for it: the next test removes peerbox, and
      // a level change still settling then reconnects to a peer that's gone.
      helloAccess = ["view", "chat", "control"];
      await apiFetch(`${viewer.routerURL}/devices/check`, { method: "POST" });
      await expect
        .poll(async () => {
          const rows = (await (await apiFetch(`${viewer.routerURL}/devices`)).json()) as { name: string; remote?: { level?: string } }[];
          return rows.find((r) => r.name === "peerbox")?.remote?.level;
        })
        .toBe("control");
    }
  });

  test("Paired devices: Remove device… removes the peer here", async ({ page }) => {
    await openPairedDevices(page);
    const row = page.locator('[data-device="peerbox"]');
    await row.locator("td").first().click();
    await page.getByRole("button", { name: "Remove device…" }).click();
    const dialog = page.getByRole("alertdialog", { name: "Remove peerbox?" });
    await expect(dialog).toContainText("(this device)");
    await expect(dialog).toContainText("never seen can't be checked");
    await dialog.getByRole("button", { name: "Remove device", exact: true }).click();
    const results = page.getByRole("dialog", { name: /peerbox removed from this/ });
    await expect(results.getByRole("list", { name: "Results by device" })).toContainText("Removed");
    await results.getByRole("button", { name: "Done" }).click();
    await expect(row).toHaveCount(0);
    const left = (await (await apiFetch(`${viewer.routerURL}/devices`)).json()) as { name: string }[];
    expect(left.map((d) => d.name)).not.toContain("peerbox");
  });

});

// The mesh network, Part 2's UI (docs/MESH-NETWORK-DESIGN.md U1–U4 and
// mockup network-reachability-v4.html), on a fresh device of its own:
// "netbox", whose Router and real Mesh Service run on fake networks (the
// Part 1 test hooks: -mesh-allow-loopback, -fake-networks with one
// "Tailscale" network on 127.0.0.1) beside a stand-in tailscaled LocalAPI
// on a Unix socket (a tailnet listing "spark" and three devices without
// mads). spark is a stand-in Mesh Service on 127.0.0.1 at netbox's mesh
// port, so netbox's own discovery probes it; netbox's own Mesh Service
// listens on another port. Loopback only: no real network, tailnet or
// tailscaled is touched.
// docs/MESH-MODE-DESIGN.md, "Reachability": mads stopping on a device is a
// certain answer (the connection is refused), so it counts on one check, not
// after a debounce; and its first good hello back counts at once too. Both
// well inside the 10 s the debounce alone used to take.
test.describe("mesh reachability", () => {
  test.describe.configure({ mode: "serial" });

  let fastModel: FastModelFixture;
  let viewer: Topology;
  let tower: StandIn;

  test.beforeAll(async () => {
    fastModel = await startFastModelFixture();
    viewer = await bootTopology({ fastModelURL: fastModel.url });
    const dir = mkdtempSync(path.join(tmpdir(), "mads-ui-smoke-reach-"));
    setupWorkspace(dir);
    const ws = await createWorkspace(viewer.routerURL, { name: "reach ws", repos: [{ path: dir, primary: true }] });
    await setConfig(viewer.routerURL, { default_workspace: ws.id, default_provider: "fake", onboarding_complete: true });
    tower = await startStandIn({ name: "tower", allow: deviceFingerprint(viewer.homeDir) });
    const added = await apiFetch(`${viewer.routerURL}/peers`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ mesh_url: tower.meshURL, fingerprint: tower.fingerprint }),
    });
    expect(added.status).toBe(201);
  });

  test.afterAll(async () => {
    try {
      await tower?.close();
    } finally {
      await viewer?.teardown();
      await fastModel?.close();
    }
  });

  const reachability = async () => {
    const r = await apiFetch(`${viewer.routerURL}/peers/tower`);
    return ((await r.json()) as { reachability: string }).reachability;
  };

  test("a device whose mads stops reads offline within one check, and back at once", async () => {
    await expect.poll(reachability).toBe("connected");

    await tower.stop();
    const stopped = Date.now();
    await expect.poll(reachability, { timeout: 9_000, intervals: [250] }).toBe("unreachable");
    expect(Date.now() - stopped).toBeLessThan(9_000);

    await tower.restart();
    const restarted = Date.now();
    await expect.poll(reachability, { timeout: 9_000, intervals: [250] }).toBe("connected");
    expect(Date.now() - restarted).toBeLessThan(9_000);
  });
});

test.describe("mesh network: set up, found devices, troubleshoot", () => {
  test.describe.configure({ mode: "serial" });
  // These devices are stand-ins that answer only what pairing and the
  // network need: Settings' Installed agents asks each for its agents too,
  // and gets the 404 an older mads gives (shown as such in its column).
  test.beforeEach(({ page }) => page.allowStatus("/harnesses"));

  let fastModel: FastModelFixture;
  let netbox: Topology;
  let lapi: FakeLocalAPI;
  let spark: StandIn;
  let meshProc: ChildProcess | undefined;
  let meshExited: Promise<void> | undefined;
  let netsFile: string;

  const freePort = () =>
    new Promise<number>((resolve, reject) => {
      const s = net.createServer();
      s.once("error", reject);
      s.listen(0, "127.0.0.1", () => {
        const p = (s.address() as AddressInfo).port;
        s.close(() => resolve(p));
      });
    });

  async function openNetbox(page: import("@playwright/test").Page) {
    await page.setExtraHTTPHeaders({ Authorization: `Bearer ${netbox.token}` });
    await page.goto(netbox.routerURL);
    await page.getByRole("button", { name: /Settings/ }).first().click();
    await expect(page.getByRole("heading", { name: "Paired devices" })).toBeVisible();
  }

  const v2code = (name: string, fingerprint: string, a: object[]) =>
    `mads-pair-2:${Buffer.from(
      JSON.stringify({ n: name, f: fingerprint, e: Math.floor(Date.now() / 1000) + 300, s: randomBytes(32).toString("base64url"), a }),
    ).toString("base64url")}`;

  test.beforeAll(async () => {
    test.setTimeout(240_000);
    fastModel = await startFastModelFixture();
    lapi = await startFakeLocalAPI();
    lapi.state.keyExpiry = new Date(Date.now() + 100 * 86_400_000).toISOString();
    const dir = mkdtempSync(path.join(tmpdir(), "mads-ui-smoke-net-"));
    netsFile = path.join(dir, "networks.json");
    writeFileSync(
      netsFile,
      JSON.stringify([{ id: "tailscale", kind: "overlay", label: "Tailscale", iface: "lo0", addrs: ["127.0.0.1"], prefixes: ["127.0.0.1/32"], dns_name: "netbox.tail0e2e.ts.net" }]),
    );
    netbox = await bootTopology({ fastModelURL: fastModel.url, routerArgs: ["-fake-networks", netsFile, "-localapi-socket", lapi.socket] });
    await (async () => {
      const ws = mkdtempSync(path.join(tmpdir(), "mads-ui-smoke-net-ws-"));
      setupWorkspace(ws);
      const w = await createWorkspace(netbox.routerURL, { name: "net ws", repos: [{ path: ws, primary: true }] });
      await setConfig(netbox.routerURL, { default_workspace: w.id, default_provider: "fake", onboarding_complete: true });
    })();
    // The mesh port every device uses (the setting): spark listens there,
    // so netbox's discovery finds it. Never the real 17380.
    const meshPort = await freePort();
    const put = await apiFetch(`${netbox.dataURL}/devices/settings`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ networks: [], port: meshPort }),
    });
    expect(put.status).toBe(200);
    spark = await startStandIn({ name: "spark", allow: deviceFingerprint(netbox.homeDir), platform: "linux", port: meshPort });
    lapi.state.peers = [
      { HostName: "spark", DNSName: "spark.tail0e2e.ts.net.", OS: "linux", TailscaleIPs: ["127.0.0.1"], Online: true },
      { HostName: "camera", DNSName: "camera.tail0e2e.ts.net.", OS: "linux", TailscaleIPs: ["127.0.0.2"], Online: false },
      { HostName: "printer", DNSName: "printer.tail0e2e.ts.net.", OS: "linux", TailscaleIPs: ["127.0.0.3"], Online: false },
      { HostName: "phone", DNSName: "phone.tail0e2e.ts.net.", OS: "iOS", TailscaleIPs: ["127.0.0.4"], Online: false },
    ];
    // netbox's own, real Mesh Service, on the same fake networks at another port.
    const meshBin = path.join(netbox.tmpDir, "mesh");
    execFileSync("go", ["build", "-tags", "mesh_loopback", "-o", meshBin, "./services/mesh"], { cwd: path.resolve(__dirname, "../.."), stdio: "inherit" });
    meshProc = spawn(
      meshBin,
      [
        "-router-url", netbox.routerURL,
        "-data-url", netbox.dataURL,
        "-mads-home", netbox.homeDir,
        "-mesh-allow-loopback",
        "-fake-networks", netsFile,
        "-localapi-socket", lapi.socket,
        "-port", String(await freePort()),
        "-mesh-name", "netbox",
        "-fs-root", "off",
      ],
      { env: cleanEnv(netbox.homeDir), stdio: ["ignore", "ignore", "inherit"] },
    );
    meshExited = new Promise((r) => meshProc!.once("exit", () => r()));
  });

  test.afterAll(async () => {
    try {
      if (meshProc && meshProc.exitCode === null) {
        meshProc.kill("SIGTERM");
        await Promise.race([meshExited, new Promise((r) => setTimeout(r, 5000))]);
        if (meshProc.exitCode === null) meshProc.kill("SIGKILL");
      }
      await spark?.close();
      await lapi?.close();
    } finally {
      await netbox?.teardown();
      await fastModel?.close();
    }
  });

  test("a fresh device: a pairing code from a device it shares no network with gives the tips", async ({ page }) => {
    page.allowStatus("/devices/pair");
    await openNetbox(page);
    await expect(page.getByRole("heading", { name: "Use mads across your devices" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Set up with Tailscale" })).toBeVisible();
    await page.getByRole("button", { name: "I have a pairing code" }).click();
    const dialog = page.getByRole("dialog", { name: "Paste a pairing code" });
    await dialog.getByLabel("Pairing code from the other device").fill(
      v2code("faraway", newDevice("faraway").fingerprint, [{ v: "direct", h: "192.168.77.20:17380", k: "lan", l: "Home" }]),
    );
    await expect(dialog.locator("[data-code-networks]")).toContainText("faraway is reachable over Home.");
    await dialog.getByRole("button", { name: "Ask to pair" }).click();
    const tips = dialog.locator('[data-tips="no_shared_network"]');
    await expect(tips).toContainText("faraway is reachable over Home. This");
    await expect(tips).toContainText("isn't on it right now");
    await expect(tips.getByRole("link", { name: "Tailscale" })).toHaveAttribute("href", "https://tailscale.com/kb/1017/install");
    // The code isn't used up: Check again asks again.
    await expect(dialog.getByRole("button", { name: "Check again" })).toBeEnabled();
    await dialog.getByRole("button", { name: "Cancel" }).click();
    // Still fresh: nothing was adopted.
    await expect(page.getByRole("heading", { name: "Use mads across your devices" })).toBeVisible();
  });

  test("Set up with Tailscale → Add devices → a found device, approved after comparing the number", async ({ page }) => {
    await openNetbox(page);
    spark.discover.open = true;
    spark.discover.vouched = false;
    await page.getByRole("button", { name: "Set up with Tailscale" }).click();
    const dialog = page.getByRole("dialog", { name: "Add your devices" });
    // The card's own state (UX polish Q3): Getting ready…, then reachable.
    await expect(dialog.locator("[data-setup-done]")).toContainText("is reachable on Tailscale. Only devices you add get in.", { timeout: 20_000 });
    // Only mads devices: spark, and the three others counted, not listed.
    const item = dialog.locator('[data-found="spark"]');
    await expect(item).toContainText("Linux · on Tailscale", { timeout: 20_000 });
    await expect(dialog).toContainText("3 other devices on your tailnet");
    await expect(dialog.locator("[data-found]")).toHaveCount(1);
    await item.getByRole("button", { name: "Add spark" }).click();
    await expect(item.locator("[data-check-code]")).toContainText(/^\d{3} \d{3}/);
    await expect(item).toContainText("Check that spark shows the same number, then approve there.");
    expect(spark.discover).toMatchObject({ commits: 1, reveals: 1 });
    // spark's user approves at control; this device says the number matched.
    spark.pair.state = "approved";
    await expect(item).toContainText("spark approved. Did it show this number?", { timeout: 15_000 });
    await item.getByRole("button", { name: "Yes, the same number" }).click();
    await expect(item).toContainText("lets this", { timeout: 15_000 });
    await expect(item).toContainText("control mads there.");
    await expect(item.getByText("Added")).toBeVisible();
    expect(spark.discover.mismatches).toBe(0);
    await dialog.getByRole("button", { name: "Done" }).click();
    spark.discover.open = false;
    // The card: Tailscale, reachable, with its key-expiry date; the check on by default.
    const card = page.locator("[data-mesh-network=tailscale]");
    await expect(card).toContainText("Tailscale");
    await expect(page.locator("[data-mesh-state]")).toHaveText("Reachable", { timeout: 20_000 });
    await expect(page.locator('[data-tailscale="expiry"]')).toContainText("Tailscale signs this");
    await page.getByText("Advanced options").first().click();
    await expect(page.getByRole("switch", { name: "Check Tailscale identity" })).toHaveAttribute("aria-checked", "true");
    // The row: no address anywhere in the default view.
    const row = page.locator('[data-device="spark"]');
    await expect(row.locator("[data-status]")).toHaveText("Connected", { timeout: 20_000 });
    await expect(row).not.toContainText("127.0.0.1");
  });

  test("a found device's request here, vouched by Tailscale: no number, and the approval says so", async ({ page }) => {
    await openNetbox(page);
    await page.getByRole("button", { name: "Add devices" }).click();
    const add = page.getByRole("dialog", { name: "Add your devices" });
    await expect(add).toBeVisible();
    // The window is open now: a device that found this one asks (as netbox's Mesh Service would record it).
    const joiner = newDevice("thinkpad").fingerprint;
    await expect
      .poll(async () => {
        const r = await apiFetch(`${netbox.dataURL}/pairing/discovered`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ fingerprint: joiner, name: "thinkpad", platform: "linux", remote: "127.0.0.9:50000", network: "tailscale", network_label: "Tailscale", check_code: "482913", vouched: true }),
        });
        return r.status;
      })
      .toBeLessThan(300);
    const prompt = page.getByRole("alertdialog", { name: "thinkpad wants to join your mesh" });
    await expect(prompt).toContainText("Tailscale confirms thinkpad is signed in to your tailnet as you.");
    // How it arrived is on the device's line (UX polish Q12/Q16).
    await expect(prompt).toContainText("on Tailscale");
    await expect(prompt.locator("[data-check-code]")).toHaveCount(0);
    await prompt.getByRole("radio", { name: "view" }).click();
    const [approve] = await Promise.all([
      page.waitForRequest((r) => r.method() === "POST" && /\/devices\/pair-requests\/[^/]+\/approve$/.test(r.url())),
      prompt.getByRole("button", { name: "Add" }).click(),
    ]);
    expect(approve.postDataJSON()).toEqual({ level: "view", shown_vouched: true });
    // Said in the dialog (which then closes itself) and under the bar.
    await expect(add.getByText("thinkpad added")).toBeVisible();
    await add.getByRole("button", { name: /Done|Skip for now/ }).click();
    await expect(page.locator('[data-device="thinkpad"]')).toBeVisible();
    const rm = await apiFetch(`${netbox.routerURL}/devices/${joiner}/remove-everywhere`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
    expect(rm.status).toBe(200);
  });

  test("leaving the page closes the setup window (keepalive close through the front door)", async ({ page }) => {
    const windowOpen = async () => {
      const r = await apiFetch(`${netbox.dataURL}/devices/discoverable`);
      const d = (await r.json()) as { until?: string };
      return Boolean(d.until) && Date.parse(d.until!) > Date.now();
    };
    await openNetbox(page);
    await page.getByRole("button", { name: "Add devices" }).click();
    await expect(page.getByRole("dialog", { name: "Add your devices" })).toBeVisible();
    await expect.poll(windowOpen, { timeout: 10_000 }).toBe(true);
    await page.reload();
    await expect.poll(windowOpen, { timeout: 10_000 }).toBe(false);
  });

  test("status: Tailscale sign-in expiring opens Troubleshoot connection with what to do", async ({ page }) => {
    spark.keyExpiry = new Date(Date.now() + 5 * 86_400_000 - 3_600_000).toISOString();
    const fp = spark.fingerprint;
    const re = await apiFetch(`${netbox.routerURL}/devices/${fp}/redial`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
    expect(re.status).toBe(200);
    await openNetbox(page);
    const row = page.locator('[data-device="spark"]');
    await expect(row.locator("[data-status]")).toHaveText("Connected · Tailscale sign-in expires in 5 days", { timeout: 20_000 });
    await expect(row).toHaveAttribute("aria-expanded", "true");
    const diag = page.locator('[data-diagnosis="tailscale_key_expiring"]');
    await expect(diag).toContainText("spark's Tailscale sign-in expires in 5 days");
    await expect(diag.getByRole("link", { name: "Open spark in the Tailscale admin console" })).toHaveAttribute("href", /login\.tailscale\.com/);
    // The only place addresses appear.
    await expect(page.locator("[data-paths]")).toContainText("127.0.0.1:");
    await expect(page.locator('[data-address-state="in_use"]')).toContainText("In use");
  });

  test("status: a device that stops answering reads Offline, and Troubleshoot opens by itself", async ({ page }) => {
    spark.keyExpiry = undefined;
    await spark.close();
    page.allowStatus("/redial");
    await expect
      .poll(async () => {
        const r = await apiFetch(`${netbox.routerURL}/devices/${spark.fingerprint}/redial`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
        return ((await r.json()) as { reachability: string }).reachability;
      }, { timeout: 20_000 })
      .toBe("unreachable");
    await openNetbox(page);
    const row = page.locator('[data-device="spark"]');
    await expect(row.locator("[data-status]")).toHaveText("Offline", { timeout: 20_000 });
    await expect(row).toHaveAttribute("data-problem", "true");
    await expect(row).toHaveAttribute("aria-expanded", "true");
    const diag = page.locator('[data-diagnosis="unreachable"]');
    await expect(diag).toContainText("spark isn't answering");
    await expect(diag).toContainText("You share Tailscale, but nothing answered there.");
    await expect(page.locator('[data-address-state="not_answering"]')).toContainText("Not answering");
  });
});
