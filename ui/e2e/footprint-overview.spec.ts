import { mkdirSync } from "node:fs";
import path from "node:path";
import { test, expect } from "./fixtures";
import { fixturePlan, fixtureReceipts } from "../src/footprint/overview/fixtures";

// The Footprint overview against the real built UI, with the Router's
// /footprint endpoints answered from the overview fixture (a cleanup or Keep
// must never touch real repos in a journey test).
const SCREENSHOT = process.env.FOOTPRINT_OVERVIEW_SCREENSHOT ?? "/private/tmp/footprint/ui-overview.png";

test("footprint overview: three cards, Keep, Ask -> dialog -> Waiting", async ({ page, routerURL }) => {
  const plan = fixturePlan();
  const receipts = fixtureReceipts();
  const calls: { method: string; path: string; body: unknown }[] = [];

  await page.route(/\/footprint(\/.*)?(\?.*)?$/, async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const body = req.postData() ? JSON.parse(req.postData()!) : undefined;
    calls.push({ method: req.method(), path: url.pathname, body });
    const json = (status: number, data: unknown) =>
      route.fulfill({ status, contentType: "application/json", body: JSON.stringify(data) });
    switch (`${req.method()} ${url.pathname}`) {
      case "GET /footprint":
        return json(200, {
          repos: [],
          totals: { safe: { items: 0, bytes: 0 }, review: { items: 0, bytes: 0 }, keep: { items: 0, bytes: 0 }, checkout: { items: 0, bytes: 0 } },
          scanned_at: new Date(Date.now() - 12 * 60_000).toISOString(),
          scanning: false,
        });
      case "POST /footprint/refresh":
        return json(202, {});
      case "GET /footprint/archive":
        return json(200, []);
      case "GET /footprint/plan":
        return json(200, plan);
      case "GET /footprint/receipts":
        return json(200, receipts);
      case "PUT /footprint/keeps": {
        const bag = plan.bags.find((b) => b.key === (body as { bag_key: string }).bag_key)!;
        bag.tier = "absent";
        delete bag.card;
        return json(200, {});
      }
      case "POST /footprint/ask": {
        const bag = plan.bags.find((b) => b.key === (body as { bag_key: string }).bag_key)!;
        bag.card!.ask_state = { status: "waiting", session_id: "ses_bg", asked_at: new Date().toISOString() };
        return json(202, {});
      }
    }
    return json(404, { error: "not in this mock" });
  });

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(routerURL);
  await page.getByRole("button", { name: "Footprint", exact: true }).click();

  const cards = page.getByTestId("overview-card");
  await expect(cards).toHaveCount(3);
  await expect(page.getByTestId("footprint-hero")).toContainText("questions for you");
  await expect(cards.nth(0)).toContainText("Mostly.");
  await expect(cards.nth(2).getByRole("button", { name: "Ask the session" })).toBeDisabled();
  await expect(cards.nth(2)).toContainText("No session made this");
  await expect(page.getByTestId("overview-receipt-group").first()).toContainText("From Remote mads access research");

  mkdirSync(path.dirname(SCREENSHOT), { recursive: true });
  await page.mouse.move(700, 20);
  await page.screenshot({ path: SCREENSHOT, fullPage: true });

  // Ask: sends, explains, then the card waits.
  await cards.nth(1).getByRole("button", { name: "Ask the session" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("I bumped the agent to check if this work has shipped.");
  await dialog.getByRole("button", { name: "Stay here" }).click();
  await expect(cards.nth(1).getByRole("button", { name: "Waiting" })).toBeDisabled();
  expect(calls.find((c) => c.path === "/footprint/ask")?.body).toEqual({ repo: "/Users/drew/repo/mads", bag_key: "bg-reveal2" });

  // Keep: the card goes, the Router heard it.
  await cards.nth(0).getByRole("button", { name: "Keep" }).click();
  await expect(cards).toHaveCount(2);
  expect(calls.find((c) => c.method === "PUT" && c.path === "/footprint/keeps")?.body).toEqual({
    repo: "/Users/drew/repo/mads",
    bag_key: "synth-stream",
  });
});
