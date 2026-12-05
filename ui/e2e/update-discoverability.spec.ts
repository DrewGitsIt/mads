import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// Update discoverability: the Update Service has found a newer release by
// itself (no click), and the app says so without being opened to Settings:
// an info dot on the rail, a once-per-version toast, and the notes in About.
test.describe.configure({ mode: "serial" });

const NOTES = Array.from({ length: 12 }, (_, i) => `- change ${i + 1}`).join("\n");
const shot = (page: Page, name: string) => (process.env.UX_SHOTS ? page.screenshot({ path: `${process.env.UX_SHOTS}/${name}.png` }) : undefined);

function status(version: string, over: Record<string, unknown> = {}) {
  return {
    current_version: "v0.0.0-e2e",
    manifest_url: "https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json",
    check: { current_version: "v0.0.0-e2e", latest_version: version, update_available: true, notes: NOTES },
    newest_known: { version, checked_at: new Date().toISOString(), manifest_url: "x", notes: NOTES },
    newest_newer: true,
    stage: { phase: "idle", done: 0, total: 0 },
    supervisor: { present: true, switch: null },
    pending_request: null,
    busy: { turns: 0, pipeline_tasks: 0 },
    ...over,
  };
}

/** The Update Service's local status, as a test can change it between reloads. */
async function stub(page: Page, current: { body: Record<string, unknown> }) {
  await page.route(/\/update\/status$/, (r) => r.fulfill({ json: current.body }));
  await page.route(/\/update\/check$/, (r) => r.fulfill({ json: (current.body as { check: unknown }).check }));
}

const toast = (page: Page) => page.getByRole("status").filter({ hasText: "is available" });
const dot = (page: Page) => page.getByRole("img", { name: /Update v.* available/ });

test("a newer release found on its own: info dot and a toast, once per version", async ({ page, routerURL }) => {
  const current = { body: status("v0.9.0") };
  await stub(page, current);
  await page.goto(routerURL);

  await expect(dot(page)).toBeVisible();
  await expect(dot(page)).toHaveAttribute("title", "Update v0.9.0 available");
  // Info blue, not the accent used for staged/pending.
  const colors = await dot(page).evaluate((el) => {
    const probe = document.createElement("i");
    probe.style.background = "var(--info)";
    document.body.append(probe);
    const info = getComputedStyle(probe).backgroundColor;
    probe.remove();
    return { dot: getComputedStyle(el).backgroundColor, info };
  });
  expect(colors.dot).toBe(colors.info);
  await expect(toast(page)).toContainText("mads v0.9.0 is available · 12 changes");
  await shot(page, "1-dot-and-toast");

  // Later hides the toast, not the dot, and survives a reload.
  await toast(page).getByRole("button", { name: "Later" }).click();
  await expect(toast(page)).toHaveCount(0);
  await expect(dot(page)).toBeVisible();
  await page.reload();
  await expect(dot(page)).toBeVisible();
  await page.waitForTimeout(500);
  await expect(toast(page)).toHaveCount(0);
  expect(await page.evaluate(() => localStorage.getItem("mads.update.dismissed"))).toBe("v0.9.0");

  // A newer version re-arms the toast.
  current.body = status("v0.10.0");
  await page.reload();
  await expect(toast(page)).toContainText("mads v0.10.0 is available");
});

test("What's new opens About with the notes, truncated, and a release link", async ({ page, routerURL }) => {
  await stub(page, { body: status("v0.9.0") });
  await page.goto(routerURL);
  await toast(page).getByRole("button", { name: "What’s new" }).click();
  const notes = page.getByTestId("release-notes");
  await expect(notes).toBeVisible();
  await expect(notes).toBeInViewport();
  expect((await notes.innerText()).split("\n")).toHaveLength(8);
  await expect(page.getByRole("button", { name: "+ 4 more" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Full release notes on GitHub" })).toHaveAttribute(
    "href",
    "https://github.com/DrewGitsIt/mads/releases/tag/v0.9.0",
  );
  await expect(page.getByRole("switch", { name: "Check for updates automatically" })).toHaveAttribute("aria-checked", "true");
  await shot(page, "3-about-notes");
  await expect(toast(page)).toHaveCount(0); // seen: it does not come back
});

test("after an update, the confirmation offers What's new once", async ({ page, routerURL }) => {
  const current = {
    body: status("v0.0.0-e2e", {
      check: { current_version: "v0.0.0-e2e", latest_version: "v0.0.0-e2e", update_available: false },
      newest_newer: false,
    }),
  };
  await stub(page, current);
  await page.addInitScript(() => {
    if (!sessionStorage.getItem("seeded")) {
      sessionStorage.setItem("seeded", "1");
      sessionStorage.setItem("mads.updatedTo", "v0.0.0-e2e");
    }
  });
  await page.goto(routerURL);
  const banner = page.getByRole("status").filter({ hasText: "Updated to v0.0.0-e2e" });
  await expect(banner).toBeVisible();
  await shot(page, "4-whats-new-after-update");
  await banner.getByRole("button", { name: "What’s new" }).click();
  await expect(page.getByTestId("release-notes")).toBeVisible();
  await expect(page.getByText("What’s new in v0.0.0-e2e")).toBeVisible();

  // Once per version: another update-confirmation for it has no action.
  await page.evaluate(() => sessionStorage.setItem("mads.updatedTo", "v0.0.0-e2e"));
  await page.reload();
  await expect(page.getByRole("status").filter({ hasText: "Updated to v0.0.0-e2e" })).toBeVisible();
  await expect(page.getByRole("status").filter({ hasText: "Updated to v0.0.0-e2e" }).getByRole("button", { name: "What’s new" })).toHaveCount(0);
});

test("a staged update shows the accent dot, not the info one, and no toast", async ({ page, routerURL }) => {
  await stub(page, { body: status("v0.9.0", { stage: { phase: "staged", version: "v0.9.0", done: 1, total: 1 } }) });
  await page.goto(routerURL);
  await expect(page.getByRole("img", { name: "Update v0.9.0 is ready" })).toBeVisible();
  await expect(dot(page)).toHaveCount(0);
  await page.waitForTimeout(500);
  await expect(toast(page)).toHaveCount(0);
});
