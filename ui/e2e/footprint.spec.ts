import { mkdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { test, expect } from "./fixtures";

// The Footprint journey against the real built UI and the shared topology,
// with the Router's /footprint endpoints answered from the real-machine
// fixture: a scan and a cleanup touch actual repos and disk, which a journey
// test must never do. Everything else (rail, config, event stream) is real.
const fixturePath = path.resolve(__dirname, "../src/footprint/fixtures/footprint.fixture.json");
const SCREENSHOT = process.env.FOOTPRINT_SCREENSHOT ?? "/private/tmp/footprint/ui-storage.png";

interface Item {
  id: string;
  branch: string;
  safety: string;
  folder?: { path: string; bytes: number };
}
interface Snapshot {
  repos: { path: string; items: Item[] }[];
  totals: unknown;
  scanned_at: string;
  scanning: boolean;
}

test("footprint journey: storage view, hover, select a group, clean up", async ({ page, routerURL }) => {
  const snapshot = JSON.parse(readFileSync(fixturePath, "utf8")) as Snapshot;
  snapshot.scanned_at = new Date().toISOString();
  const calls: { path: string; body: unknown }[] = [];

  await page.route(/\/footprint(\/.*)?(\?.*)?$/, async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const body = req.postData() ? JSON.parse(req.postData()!) : undefined;
    calls.push({ path: url.pathname, body });
    const json = (status: number, data: unknown) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(data) });

    switch (url.pathname) {
      case "/footprint":
        return json(200, snapshot);
      case "/footprint/refresh":
        return json(202, {});
      case "/footprint/archive":
        return json(200, []);
      case "/footprint/cleanup/plan":
      case "/footprint/cleanup": {
        const ids = new Set<string>(body.items);
        const items = snapshot.repos.flatMap((r) => r.items.filter((i) => ids.has(i.id)).map((i) => ({ r, i })));
        const steps = items.map(({ r, i }) => ({
          id: i.id,
          repo: r.path,
          branch: i.branch,
          folder: i.folder?.path,
          bytes: i.folder?.bytes ?? 0,
          archive_ref: `refs/mads/archive/2026-11-09/${i.branch}`,
          safety: i.safety,
        }));
        const bytes = steps.reduce((s, a) => s + a.bytes, 0);
        if (url.pathname.endsWith("/plan")) {
          return json(200, {
            mode: body.mode,
            actions: steps,
            skipped: [],
            bytes,
            folders: steps.filter((s) => s.folder).length,
            branches: steps.length,
            discards: 0,
            repos: new Set(steps.map((s) => s.repo)).size,
          });
        }
        for (const r of snapshot.repos) r.items = r.items.filter((i) => !ids.has(i.id));
        return json(200, { done: steps, skipped: [], bytes });
      }
    }
    return json(404, { error: "not in this mock" });
  });

  // The Overview is the default view; this journey is the Storage one.
  await page.addInitScript(() => localStorage.setItem("mads.footprint.view", "storage"));
  await page.setViewportSize({ width: 1440, height: 860 });
  await page.goto(routerURL);
  await page.getByRole("button", { name: "Footprint", exact: true }).click();

  // The header's one number: the fixture's safe bytes.
  await expect(page.getByTestId("footprint-hero")).toContainText("21.4 GB");
  await expect(page.getByTestId("footprint-hero")).toContainText("108 branches");
  await expect.poll(() => calls.some((c) => c.path === "/footprint/refresh")).toBe(true);

  // Hover a block: the card with its evidence dots.
  const keep = page.locator('[data-testid="footprint-canvas"] button[data-safety="keep"]').first();
  await keep.hover();
  const card = page.getByTestId("footprint-hover-card");
  await expect(card).toBeVisible();
  await expect(card).toContainText("Keep");
  await expect(card.getByTestId("evidence-dots")).toBeVisible();

  // A group's label selects its safe blocks.
  await page.getByRole("button", { name: /^Select the Safe items of Android to iOS port/ }).click();
  const pill = page.getByTestId("footprint-pill");
  await expect(pill).toContainText("20 selected");
  await page.mouse.move(700, 30); // the empty header bar, off the rail and the blocks
  await expect(card).toHaveCount(0);

  mkdirSync(path.dirname(SCREENSHOT), { recursive: true });
  await page.screenshot({ path: SCREENSHOT });

  // Clean up… → the plan's wording → confirm → toast.
  await pill.getByRole("button", { name: "Clean up…" }).click();
  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toContainText("Removes 20 folders and 20 branches");
  await expect(dialog).toContainText("restore from Recently cleaned");
  await dialog.getByRole("button", { name: "Clean up", exact: true }).click();
  await expect(page.getByText(/^Cleaned up 17\.1 GB$/)).toBeVisible();
  await expect(pill).toHaveCount(0);

  const cleanup = calls.find((c) => c.path === "/footprint/cleanup");
  expect((cleanup?.body as { mode: string; items: string[] }).items).toHaveLength(20);
  // Re-read after the cleanup: only the group's two Keep folders are left.
  await expect(page.getByRole("button", { name: "Select the Safe items of Android to iOS port (2 items)" })).toBeVisible();
});
