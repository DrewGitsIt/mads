import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// Opening About must leave the settings pane scrollable, whatever the size of
// the window and whatever the release notes contain. Release notes carry long
// unbroken strings (commit URLs); one used to stretch the pane sideways.
const NOTES = [
  "- Remote update from Paired devices",
  ...Array.from({ length: 30 }, (_, i) => `- change ${i}: ${"word ".repeat(20)}`),
  `- full diff: https://github.com/DrewGitsIt/mads/compare/v0.1.0-rc.8...v0.1.0-rc.9?${"x".repeat(240)}`,
].join("\n");

const CHECK = { current_version: "v0.0.0-e2e", latest_version: "v9.9.9", update_available: true, notes: NOTES };

async function stubUpdate(page: Page) {
  await page.route(/\/update\/status$/, (r) =>
    r.fulfill({
      json: {
        current_version: "v0.0.0-e2e",
        manifest_url: "",
        check: CHECK,
        stage: { phase: "staged", version: "v9.9.9", done: 1, total: 1 },
        supervisor: { present: true, switch: null },
        pending_request: null,
        busy: { turns: 0, pipeline_tasks: 0 },
      },
    }),
  );
  await page.route(/\/update\/check$/, (r) => r.fulfill({ json: CHECK }));
}

const pane = (page: Page) => page.locator('section#about').locator('xpath=ancestor::div[contains(@class,"body")][1]');

for (const [w, h] of [
  [1280, 800],
  [1440, 900],
  [1024, 700],
  [1280, 600],
]) {
  test(`settings pane still scrolls after opening About (${w}x${h})`, async ({ page, routerURL }) => {
    await page.setViewportSize({ width: w, height: h });
    await stubUpdate(page);
    await page.goto(routerURL);
    await page.getByRole("button", { name: "Settings" }).click();
    await page.getByRole("button", { name: "About mads" }).click();
    await expect(page.getByTestId("update-status")).toContainText("v9.9.9 is ready to install");
    await expect(page.getByTestId("release-notes")).toBeVisible();
    // A short preview first; the long notes (and their 240-character URL) open on "+ N more".
    await expect(page.getByTestId("release-notes").locator("li")).toHaveCount(4);
    await page.getByRole("button", { name: "+ 28 more" }).click();
    await expect(page.getByTestId("release-notes").locator("li")).toHaveCount(32);

    const metrics = () =>
      pane(page).evaluate((el) => ({
        top: el.scrollTop,
        sideways: el.scrollWidth - el.clientWidth,
        page: document.scrollingElement!.scrollTop,
      }));
    // Settled at the bottom, no sideways stretch, and the page itself never moves.
    await expect.poll(async () => (await metrics()).sideways).toBe(0);
    expect((await metrics()).page).toBe(0);

    const before = (await metrics()).top;
    await page.mouse.move(w / 2 + 100, h / 2);
    await page.mouse.wheel(0, -300);
    await expect.poll(async () => (await metrics()).top).toBeLessThan(before);

    // Away and back: the pane scrolls again.
    await page.getByRole("button", { name: "Sessions", exact: true }).first().click();
    await page.getByRole("button", { name: "Settings" }).click();
    await expect(pane(page)).toBeVisible();
    await page.mouse.move(w / 2 + 100, h / 2);
    const top = await pane(page).evaluate((el) => el.scrollTop);
    await page.mouse.wheel(0, -200);
    await expect.poll(() => pane(page).evaluate((el) => el.scrollTop)).toBeLessThan(top);
    expect((await metrics()).sideways).toBe(0);
  });
}
