import { test, expect } from "./fixtures";

// Decision 23: services switched under an open window. The Router's /version
// is stubbed to change across an event-stream drop; the window must say so and
// reload itself, then confirm.
test.describe.configure({ mode: "serial" });

test("a changed Router version after the event stream returns reloads the window", async ({ page, routerURL }) => {
  let version = "v1.0.0-e2e";
  let hits = 0;
  await page.route(/\/version$/, (route) => {
    hits++;
    return route.fulfill({ json: { version, dirty: false, stamped: true } });
  });

  // The Update Service's status follows the version: once the services are v2, their last switch was done.
  await page.route(/\/update\/status$/, (route) =>
    route.fulfill({
      json: {
        current_version: version,
        manifest_url: "",
        check: null,
        stage: { phase: "idle", done: 0, total: 0 },
        supervisor: {
          present: true,
          switch: version === "v2.0.0-e2e" ? { phase: "done", to: version, from: "v1.0.0-e2e", at: new Date().toISOString() } : null,
        },
        pending_request: null,
        busy: { turns: 0, pipeline_tasks: 0 },
      },
    }),
  );
  page.allowStatus("/events"); // the aborted stream opens log as failed loads
  // The window boots while the stream is down (the Router is being switched) ...
  let dropEvents = true;
  await page.route(/\/events(\?|$)/, (route) => (dropEvents ? route.abort() : route.continue()));
  await page.goto(routerURL);
  await expect(page.getByRole("navigation", { name: "Main navigation" })).toBeVisible();
  await expect.poll(() => hits).toBeGreaterThan(0); // the boot baseline is read
  // ... and returns against a different version.
  await expect(page.getByText("Live updates paused")).toBeVisible({ timeout: 15_000 });
  version = "v2.0.0-e2e";
  dropEvents = false;

  await expect(page.getByTestId("update-restarting")).toContainText("Updating to v2.0.0-e2e…", { timeout: 15_000 });
  // ... then it reloads on its own and confirms (the new services' status tells the outcome).
  await page.waitForEvent("load", { timeout: 15_000 });
  await expect(page.getByText("Updated to v2.0.0-e2e ✓", { exact: true })).toBeVisible();
});

test("a failed lazy chunk reloads the window", async ({ page, routerURL }) => {
  await page.route(/\/version$/, (route) =>
    route.fulfill({ json: { version: "v1.0.0-e2e", dirty: false, stamped: true } }),
  );
  await page.goto(routerURL);
  await expect(page.getByRole("navigation", { name: "Main navigation" })).toBeVisible();
  const loaded = page.waitForEvent("load", { timeout: 15_000 });
  await page.evaluate(() => window.dispatchEvent(new Event("vite:preloadError", { cancelable: true })));
  await expect(page.getByTestId("update-restarting")).toBeVisible();
  await loaded;
});
