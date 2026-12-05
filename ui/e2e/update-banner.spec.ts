import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// One banner for an update, with its steps: the services' restart and the
// app's own install. It names the device that asked, and the generic "live
// updates paused" warning stays out of the way while the services restart.
test.describe.configure({ mode: "serial" });

const BY = { device: "M".repeat(52), name: "Drews-MacBook-Air" };
const shot = (page: Page, name: string) => (process.env.UX_SHOTS ? page.screenshot({ path: `${process.env.UX_SHOTS}/${name}.png` }) : undefined);

function status(over: Record<string, unknown>) {
  return {
    current_version: "v0.0.0-e2e",
    manifest_url: "",
    check: null,
    stage: { phase: "staged", version: "v0.1.0-rc.9", done: 1, total: 1 },
    supervisor: { present: true, switch: null },
    pending_request: null,
    busy: { turns: 0, pipeline_tasks: 0 },
    ...over,
  };
}

async function stubStatus(page: Page, body: Record<string, unknown>) {
  await page.route(/\/update\/status$/, (r) => r.fulfill({ json: body }));
}

/** A shell that can install its own update (a .deb). */
async function withAppBridge(page: Page) {
  await page.addInitScript(() => {
    (window as unknown as { mads: unknown }).mads = {
      app: {
        info: async () => ({ kind: "deb", version: "0.1.0-rc.9", shellApi: 9, canInstall: true }),
        installStaged: async () => ({ ok: true, version: "v0.1.0-rc.9" }),
        relaunch: async () => undefined,
      },
    };
  });
}

test("one banner, two steps: services restart when idle, then the app", async ({ page, routerURL }) => {
  await withAppBridge(page);
  await stubStatus(
    page,
    status({
      pending_request: { name: "v0.1.0-rc.9", mode: "when_idle", requested_at: "", by: BY },
      supervisor: { present: true, switch: { phase: "waiting_idle", to: "v0.1.0-rc.9", at: "", by: BY, busy: { turns: 2, pipeline_tasks: 0 } } },
      busy: { turns: 2, pipeline_tasks: 0 },
      app: { kind: "deb", action: "install", staged_version: "v0.1.0-rc.9", target_version: "v0.1.0-rc.9" },
    }),
  );
  await page.goto(routerURL);
  const banner = page.getByRole("status").filter({ hasText: "Updating mads to v0.1.0-rc.9" });
  await expect(banner).toBeVisible();
  await expect(banner).toContainText("Started from Drews-MacBook-Air");
  await expect(banner.locator('[data-step="Services"]')).toContainText("Restarts when idle (2 working)");
  await expect(banner.locator('[data-step="App"]')).toContainText("v0.1.0-rc.9 is ready to install");
  await expect(banner.getByRole("button", { name: "Install app update" })).toBeVisible();
  await expect(banner.getByRole("button", { name: "Restart now" })).toHaveCount(0); // decision 29
  await expect(banner.getByRole("button", { name: "Later" })).toBeVisible();
  // One banner, not one per half.
  await expect(page.getByRole("status").filter({ hasText: "mads" }).filter({ hasText: /Updating|ready/ })).toHaveCount(1);
  await shot(page, "5-after-two-steps");
});

test("an app that can't update itself gets a plain download link, not an error", async ({ page, routerURL }) => {
  // A shell from before the update bridge: window.mads exists, window.mads.app doesn't.
  await page.addInitScript(() => {
    (window as unknown as { mads: unknown }).mads = {};
  });
  const check = { current_version: "v0.0.0-e2e", latest_version: "v0.1.0-rc.9", update_available: true, app_update_available: true, app_release_url: "https://example.test/release" };
  await stubStatus(
    page,
    status({
      check,
      pending_request: { name: "v0.1.0-rc.9", mode: "when_idle", requested_at: "", by: BY },
      supervisor: { present: true, switch: { phase: "waiting_idle", to: "v0.1.0-rc.9", at: "", by: BY, busy: { turns: 0, pipeline_tasks: 0 } } },
    }),
  );
  await page.route(/\/update\/check$/, (r) => r.fulfill({ json: check }));
  await page.goto(routerURL);
  const banner = page.getByRole("status").filter({ hasText: "Updating mads to v0.1.0-rc.9" });
  await expect(banner.locator('[data-step="App"]')).toContainText("can't update itself");
  await expect(banner.getByRole("button", { name: "Download the new app" })).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  await shot(page, "5-after-old-shell");
});

test("while the services restart, the dropped event stream is not a second warning", async ({ page, routerURL }) => {
  page.allowStatus("/events"); // the aborted stream opens log as failed loads
  await stubStatus(
    page,
    status({
      supervisor: { present: true, switch: { phase: "switching", to: "v0.1.0-rc.9", at: "", by: BY } },
    }),
  );
  await page.route(/\/events(\?|$)/, (r) => r.abort());
  await page.goto(routerURL);
  await expect(page.getByRole("status").filter({ hasText: "Updating mads to v0.1.0-rc.9" })).toBeVisible();
  // Long enough for the stream to have failed twice (the warning's own threshold).
  await page.waitForTimeout(6000);
  await shot(page, "5-after-restarting");
  await expect(page.getByText("Live updates paused")).toHaveCount(0);
});
