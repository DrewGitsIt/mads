import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";

// A paired device that runs an older release than this device knows of: the
// row says so without overflowing, the badge opens the row like the rest of
// it, and the details put the Update action where it can be reached.
const FP = "M".repeat(52);
const NOW = new Date().toISOString();

const ROW = (over: Record<string, unknown> = {}) => ({
  id: FP,
  name: "Drews-MacBook-Air",
  fingerprint: FP,
  grant: { level: "chat" },
  pairing: { paired_at: NOW, paired_by: "me", how: "code" },
  remote: { platform: "darwin", level: "admin" },
  created_at: NOW,
  updated_at: NOW,
  reachability: "connected",
  mads_version: "v0.1.0-rc.8",
  version_compare: "different",
  checked_at: NOW,
  ...over,
});

async function stub(page: Page, row: Record<string, unknown>, behind = true) {
  await page.route(/\/devices$/, (r) => (r.request().method() === "GET" ? r.fulfill({ json: [row] }) : r.continue()));
  // Opening the section checks every pairing at once and its answer replaces the rows.
  await page.route(/\/devices\/check$/, (r) => r.fulfill({ json: { devices: [row] } }));
  await page.route(/\/update\/behind/, (r) =>
    r.fulfill({
      json: {
        newest_known: { version: "v0.1.0-rc.9", checked_at: "2026-12-02T08:12:00" },
        behind: behind ? ["v0.1.0-rc.8"] : [],
      },
    }),
  );
}

async function openDevices(page: Page, routerURL: string, w: number, h: number) {
  await page.setViewportSize({ width: w, height: h });
  await page.goto(routerURL);
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "Paired devices" }).click();
  await expect(page.locator("tr[data-device]")).toBeVisible();
}

const shot = (page: Page, name: string) => (process.env.UX_SHOTS ? page.screenshot({ path: `${process.env.UX_SHOTS}/${name}.png` }) : undefined);

/** How far the row's table reaches past its card on the right, in px. */
const spill = (page: Page) =>
  page.locator("tr[data-device]").evaluate((tr) => {
    const table = tr.closest("table")!;
    const card = table.parentElement!;
    return Math.max(table.scrollWidth - card.clientWidth, table.getBoundingClientRect().right - card.getBoundingClientRect().right, 0);
  });

for (const [w, h] of [
  [1280, 800],
  [1024, 700],
  [900, 600],
  [800, 600],
]) {
  test(`the update badge fits its row, adding no spill (${w}x${h})`, async ({ page, routerURL }) => {
    await stub(page, ROW());
    await openDevices(page, routerURL, w, h);
    const badge = page.locator("[data-update-available]");
    await expect(badge).toBeVisible();
    // The badge stands in for "Different mads" on the same row.
    await expect(page.locator("tr[data-device] [data-version-tag]")).toHaveCount(0);
    await shot(page, `2-row-${w}x${h}`);
    const nameCell = page.locator("tr[data-device] td").first();
    const [cell, tag] = await Promise.all([nameCell.boundingBox(), badge.boundingBox()]);
    expect(tag!.x + tag!.width).toBeLessThanOrEqual(cell!.x + cell!.width + 1);
    const withBadge = await spill(page);
    // The same row without the badge is the floor: at a very narrow width the table's
    // other columns may still reach out, but the badge itself must add nothing.
    // The floor: the same row in a fresh window with nothing to update to.
    const bare = await page.context().browser()!.newContext({ viewport: { width: w, height: h } });
    const other = await bare.newPage();
    await stub(other, ROW(), false);
    await openDevices(other, routerURL, w, h);
    await expect(other.locator("[data-update-available]")).toHaveCount(0);
    await expect(other.locator("tr[data-device] [data-version-tag]")).toHaveText("Different mads");
    const without = await spill(other);
    await bare.close();
    expect(withBadge).toBeLessThanOrEqual(without + 1);
    if (w >= 900) expect(withBadge).toBe(0);
  });
}

test("clicking the update badge opens the row and brings the Update button into view, without starting anything", async ({ page, routerURL }) => {
  await stub(page, ROW());
  // An admin row reads that device's update events and activity, which this stub doesn't have.
  page.allowStatus("/peers/");
  page.allowStatus("/devices/activity");
  let started = 0;
  await page.route(/\/update\/remote|\/devices\/[A-Z2-7]+\/update/, (r) => {
    if (r.request().method() === "POST") started++;
    return r.continue();
  });
  await openDevices(page, routerURL, 1280, 800);
  const row = page.locator("tr[data-device]");
  await expect(row).toHaveAttribute("aria-expanded", "false");
  await page.locator("[data-update-available]").click();
  await expect(row).toHaveAttribute("aria-expanded", "true");
  await shot(page, "3-after-badge-click");
  const button = page.locator("[data-update-button]");
  await expect(button).toBeVisible();
  await expect(button).toBeFocused();
  expect(started).toBe(0);
  // A second click on the badge closes the row, like any other click on it.
  await page.locator("[data-update-available]").click();
  await expect(row).toHaveAttribute("aria-expanded", "false");
});
