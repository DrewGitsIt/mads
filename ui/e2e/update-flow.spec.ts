import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// The one-click update, end to end in the window (docs/RELEASES-DESIGN.md
// decisions 27-32): About's one Update button, the wait with its live count and
// Cancel, the countdown panel, the restarting screen, "Updated ✓", the rollback
// notice, and the notice for an update another device asked for. The Update
// Service's /update/status and the routes the window answers it with are
// stubbed (a stateful stand-in for `mads up`); the window is the real one.
test.describe.configure({ mode: "serial" });

const VERSION = "v0.0.0-e2e";
const TARGET = "v0.1.0-rc.9";
const BY = { device: "M".repeat(52), name: "laptop" };
const shot = (page: Page, name: string) => (process.env.UX_SHOTS ? page.screenshot({ path: `${process.env.UX_SHOTS}/${name}.png` }) : undefined);

type Body = Record<string, unknown>;
interface Stub {
  body: Body;
  /** The requests the window made of the stand-in, as "METHOD path body". */
  calls: string[];
}

const NOTES = ["- Faster session list on large workspaces", "- Fixes a rare hang when linking devices", "- Pipeline tasks keep their place after a restart", "- Quieter update notices", "- Smaller things"].join("\n");

function status(over: Body = {}): Body {
  return {
    current_version: VERSION,
    manifest_url: "https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json",
    check: { current_version: VERSION, latest_version: TARGET, update_available: true, notes: NOTES, checked_at: new Date(Date.now() - 12 * 60_000).toISOString() },
    newest_known: { version: TARGET, checked_at: new Date().toISOString(), manifest_url: "x", notes: NOTES },
    newest_newer: true,
    stage: { phase: "staged", version: TARGET, done: 1, total: 1 },
    supervisor: { present: true, switch: null },
    pending_request: null,
    busy: { turns: 0, pipeline_tasks: 0 },
    ...over,
  };
}

const waiting = (turns: number, by?: typeof BY): Body =>
  status({
    pending_request: { name: TARGET, mode: "when_idle", requested_at: "2026-12-05T11:59:00Z", by },
    supervisor: { present: true, switch: { phase: "waiting_idle", to: TARGET, at: new Date().toISOString(), by, busy: { turns, pipeline_tasks: 0 } } },
    busy: { turns, pipeline_tasks: 0 },
  });

const counting = (inMs: number, by?: typeof BY): Body =>
  status({
    pending_request: { name: TARGET, mode: "when_idle", requested_at: "2026-12-05T11:59:00Z", by },
    supervisor: {
      present: true,
      switch: { phase: "countdown", to: TARGET, at: new Date().toISOString(), by, deadline: new Date(Date.now() + inMs).toISOString(), countdown_seconds: 3 },
    },
  });

const finished = (phase: "done" | "rolled_back", over: Body = {}): Body =>
  status({
    stage: { phase: "idle", done: 0, total: 0 },
    check: { current_version: VERSION, latest_version: VERSION, update_available: false },
    newest_newer: false,
    supervisor: { present: true, switch: { phase, to: phase === "done" ? VERSION : TARGET, from: phase === "done" ? "v0.0.0-old" : VERSION, at: new Date().toISOString(), detail: phase === "rolled_back" ? "the new services never became healthy" : undefined } },
    ...over,
  });

/** Stands in for the Update Service and `mads up`: /update/status follows `stub.body`, the window's requests change it. */
async function stubUpdate(page: Page, body: Body): Promise<Stub> {
  const stub: Stub = { body, calls: [] };
  // /version and the status must agree about the running version, as one Router's do.
  await page.route(/\/version$/, (r) => r.fulfill({ json: { version: VERSION, dirty: false, stamped: true } }));
  await page.route(/\/update\/status$/, (r) => r.fulfill({ json: stub.body }));
  await page.route(/\/update\/check$/, (r) => r.fulfill({ json: stub.body.check }));
  await page.route(/\/update\/(apply|countdown)$/, async (r) => {
    const req = r.request();
    stub.calls.push(`${req.method()} ${new URL(req.url()).pathname} ${req.postData() ?? ""}`.trim());
    if (req.method() === "POST" && req.url().endsWith("/apply")) stub.body = waiting(2);
    if (req.method() === "DELETE") stub.body = status();
    if (req.url().endsWith("/countdown") && req.postData()?.includes("cancel")) stub.body = status();
    if (req.url().endsWith("/countdown") && req.postData()?.includes("proceed")) {
      stub.body = status({ pending_request: null, supervisor: { present: true, switch: { phase: "switching", to: TARGET, at: new Date().toISOString() } } });
    }
    await r.fulfill({ json: stub.body });
  });
  return stub;
}

async function openAbout(page: Page, routerURL: string) {
  await page.goto(routerURL);
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "About mads" }).click();
}

const toast = (page: Page, text: string | RegExp) => page.getByRole("status").filter({ hasText: text });

test("ready, click, waiting with a live count, countdown, cancel", async ({ page, routerURL }) => {
  const stub = await stubUpdate(page, status());
  await openAbout(page, routerURL);

  // Ready: one primary button, a Downloaded chip, a short preview of the notes.
  const card = page.getByTestId("update-state");
  await expect(card.getByTestId("update-status")).toContainText(`${TARGET} is ready to install`);
  await expect(card.getByText("Downloaded")).toBeVisible();
  await expect(page.getByText("You’re on v0.0.0-e2e · Last checked 12 min ago")).toBeVisible();
  await expect(card.getByTestId("release-notes").locator("li")).toHaveCount(4);
  await expect(card.getByRole("link", { name: `What’s new in ${TARGET} →` })).toBeVisible();
  const button = card.getByRole("button", { name: `Update to ${TARGET}` });
  await expect(button).toBeEnabled();
  await expect(card.getByRole("button", { name: /Update to|Download|Restart|Later/ })).toHaveCount(1);
  await shot(page, "about-ready");

  // Click: the request goes in as when_idle, and the card says what it waits for.
  await button.click();
  await expect(card.getByText("Waiting for 2 sessions to finish…")).toBeVisible();
  await expect(card.getByText("mads updates as soon as they're idle.")).toBeVisible();
  expect(stub.calls[0]).toMatch(/^POST \/update\/apply .*"mode":"when_idle"/);
  await expect(card.getByRole("button", { name: `Update to ${TARGET}` })).toHaveCount(0);
  await shot(page, "about-waiting");

  // The count is live.
  stub.body = waiting(1);
  await expect(card.getByText("Waiting for 1 session to finish…")).toBeVisible({ timeout: 8000 });

  // Everything idle: the countdown panel, over whatever surface is showing.
  stub.body = counting(30_000);
  const panel = toast(page, "mads restarts in 3…");
  await expect(panel).toBeVisible({ timeout: 8000 });
  await expect(panel).toContainText("One restart updates services and app.");
  await shot(page, "countdown");

  // Cancel answers the countdown with cancel, and the panel goes.
  await panel.getByRole("button", { name: "Cancel" }).click();
  await expect(panel).toHaveCount(0);
  expect(stub.calls.some((c) => c.startsWith("POST /update/countdown") && c.includes('"cancel"'))).toBe(true);
  expect(stub.calls.some((c) => c.includes('"proceed"'))).toBe(false);
  await expect(card.getByRole("button", { name: `Update to ${TARGET}` })).toBeVisible({ timeout: 8000 });
});

test("Cancel in About withdraws a waiting request", async ({ page, routerURL }) => {
  const stub = await stubUpdate(page, waiting(2));
  await openAbout(page, routerURL);
  const card = page.getByTestId("update-state");
  await expect(card.getByText("Waiting for 2 sessions to finish…")).toBeVisible();
  await card.getByRole("button", { name: "Cancel" }).click();
  await expect(card.getByRole("button", { name: `Update to ${TARGET}` })).toBeVisible();
  expect(stub.calls.some((c) => c.startsWith("DELETE /update/apply"))).toBe(true);
});

test("downloading: a progress line and the button there but disabled", async ({ page, routerURL }) => {
  await stubUpdate(page, status({ stage: { phase: "downloading", version: TARGET, done: 62_000_000, total: 100_000_000 } }));
  await openAbout(page, routerURL);
  const card = page.getByTestId("update-state");
  await expect(card.getByTestId("update-progress")).toHaveText(`Downloading ${TARGET}… 62% of 100 MB`);
  await expect(card.getByRole("button", { name: `Update to ${TARGET}` })).toBeDisabled();
});

test("countdown reaches zero: proceed is answered, then the restarting screen, then Updated", async ({ page, routerURL }) => {
  const stub = await stubUpdate(page, counting(2200));
  await page.goto(routerURL);
  await expect(toast(page, /mads restarts in [23]…/)).toBeVisible();
  await expect.poll(() => stub.calls.filter((c) => c.includes('"proceed"')).length, { timeout: 8000 }).toBe(1);
  // The switch is under way: the whole window says so.
  const restarting = page.getByTestId("update-restarting");
  await expect(restarting).toContainText(`Updating to ${TARGET}…`, { timeout: 8000 });
  // The services are back on the new version: the window tells it, once.
  stub.body = finished("done");
  await expect(restarting).toHaveCount(0, { timeout: 8000 });
  await expect(toast(page, `Updated to ${VERSION} ✓`)).toBeVisible();
  expect(stub.calls.filter((c) => c.includes('"proceed"'))).toHaveLength(1);
});

test("Updated ✓: dismissible, What's new opens the notes, and it does not come back", async ({ page, routerURL }) => {
  await stubUpdate(page, finished("done", { newest_known: { version: VERSION, checked_at: new Date().toISOString(), manifest_url: "x", notes: NOTES } }));
  await page.goto(routerURL);
  const confirmed = toast(page, `Updated to ${VERSION} ✓`);
  await expect(confirmed).toBeVisible();
  await shot(page, "confirmed");
  await expect(confirmed.getByRole("button", { name: "What’s new" })).toBeVisible();
  await confirmed.getByRole("button", { name: "Dismiss" }).click();
  await expect(confirmed).toHaveCount(0);
  await page.reload();
  await page.waitForTimeout(800);
  await expect(confirmed).toHaveCount(0);
});

test("Updated ✓ hides itself after about 8 seconds when nobody dismisses it", async ({ page, routerURL }) => {
  await stubUpdate(page, finished("done", { newest_known: { version: VERSION, checked_at: new Date().toISOString(), manifest_url: "x", notes: NOTES } }));
  await page.goto(routerURL);
  const confirmed = toast(page, `Updated to ${VERSION} ✓`);
  await expect(confirmed).toBeVisible();
  await expect(confirmed).toHaveCount(0, { timeout: 12_000 });
  expect(await page.evaluate(() => localStorage.getItem("mads.update.outcome"))).not.toBeNull();
});

test("rolled back: a dismissible notice that stays, with Details", async ({ page, routerURL }) => {
  await stubUpdate(page, finished("rolled_back", { stage: { phase: "idle", done: 0, total: 0 } }));
  await page.goto(routerURL);
  const notice = page.getByRole("alert").filter({ hasText: "Couldn’t update to" });
  await expect(notice).toContainText(`Couldn’t update to ${TARGET}`);
  await expect(notice).toContainText(`mads went back to ${VERSION}.`);
  await shot(page, "rolled-back");
  // It waits for the ×: no timer.
  await page.waitForTimeout(2500);
  await expect(notice).toBeVisible();
  await notice.getByRole("button", { name: "Details" }).click();
  await expect(page.getByTestId("update-status")).toContainText("went back to");
  await expect(notice).toHaveCount(0);
});

test("rolled back: the × dismisses it, and it is not told again", async ({ page, routerURL }) => {
  await stubUpdate(page, finished("rolled_back"));
  await page.goto(routerURL);
  const notice = page.getByRole("alert").filter({ hasText: "Couldn’t update to" });
  await expect(notice).toBeVisible();
  await notice.getByRole("button", { name: "Dismiss" }).click();
  await expect(notice).toHaveCount(0);
  await page.reload();
  await page.waitForTimeout(800);
  await expect(notice).toHaveCount(0);
});

test("another device is updating this one: a dismissible notice, then the same countdown", async ({ page, routerURL }) => {
  const stub = await stubUpdate(page, waiting(1, BY));
  await page.goto(routerURL);
  const notice = toast(page, `laptop is updating this device to ${TARGET}`);
  await expect(notice).toBeVisible();
  await expect(notice).toContainText("Waits for 1 session to finish.");
  await shot(page, "remote-notice");
  await notice.getByRole("button", { name: "Dismiss" }).click();
  await expect(notice).toHaveCount(0);

  // Idle: the countdown, which this device's user can cancel.
  stub.body = counting(30_000, BY);
  const panel = toast(page, "laptop is updating this device · restarts in 3…");
  await expect(panel).toBeVisible({ timeout: 8000 });
  await expect(panel.getByRole("button", { name: "Cancel" })).toBeVisible();
  await panel.getByRole("button", { name: "Cancel" }).click();
  await expect(panel).toHaveCount(0);
  expect(stub.calls.some((c) => c.includes('"cancel"'))).toBe(true);
});

test("an update asked for while the window is open is noticed without any click", async ({ page, routerURL }) => {
  const stub = await stubUpdate(page, status());
  await page.goto(routerURL);
  await page.waitForTimeout(500);
  stub.body = waiting(2, BY);
  await expect(toast(page, `laptop is updating this device to ${TARGET}`)).toBeVisible({ timeout: 10_000 });
});

test("no mads up: the can't-update-here text and no Update button", async ({ page, routerURL }) => {
  await stubUpdate(page, status({ supervisor: { present: false, switch: null } }));
  await openAbout(page, routerURL);
  await expect(page.getByTestId("update-status")).toContainText("this mads can't switch to it");
  await expect(page.getByRole("button", { name: /Update to/ })).toHaveCount(0);
});

test("an app that can't update itself gets a plain download link, not an error or a second button", async ({ page, routerURL }) => {
  // A shell from before the update bridge: window.mads exists, window.mads.app doesn't.
  await page.addInitScript(() => {
    (window as unknown as { mads: unknown }).mads = {};
  });
  const check = { current_version: VERSION, latest_version: TARGET, update_available: true, app_update_available: true, app_release_url: "https://example.test/release", notes: NOTES };
  await stubUpdate(page, status({ check }));
  await openAbout(page, routerURL);
  await expect(page.getByTestId("app-update-status")).toContainText("can't update itself");
  await expect(page.getByRole("button", { name: "Download the new app" })).toBeVisible();
  await expect(page.getByRole("button", { name: `Update to ${TARGET}` })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
});

test("while the services restart, the dropped event stream is not a second warning", async ({ page, routerURL }) => {
  page.allowStatus("/events"); // the aborted stream opens log as failed loads
  await stubUpdate(page, status({ supervisor: { present: true, switch: { phase: "switching", to: TARGET, at: new Date().toISOString() } } }));
  await page.route(/\/events(\?|$)/, (r) => r.abort());
  await page.goto(routerURL);
  await expect(page.getByTestId("update-restarting")).toContainText(`Updating to ${TARGET}…`);
  // Long enough for the stream to have failed twice (the warning's own threshold).
  await page.waitForTimeout(6000);
  await shot(page, "restarting");
  await expect(page.getByText("Live updates paused")).toHaveCount(0);
});
