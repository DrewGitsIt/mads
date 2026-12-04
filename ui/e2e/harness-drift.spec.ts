import { test, expect } from "./fixtures";
import { apiFetch } from "./lib/auth";
import { createSession } from "./lib/seed";

// A session whose harness is updated under it says so, and its restart
// clears the notice (docs/HARNESS-DETECTION-DESIGN.md, version tracking).
// The shared topology runs the fake provider, which records no harness, so
// the session's start and the update are written to the event log as the
// session runner and the router would write them for codex.
test.describe("harness updated under a running session", () => {
  test.describe.configure({ mode: "serial" });

  test("shows the update and clears it on Restart agent", async ({ page, routerURL }) => {
    const dataURL = process.env.MADS_DATA_URL!;
    const name = `e2e harness drift ${Date.now()}`;
    const s = await createSession(routerURL, { name, provider: "fake", isolation: "current_dir" });
    const post = async (body: unknown) => {
      const res = await apiFetch(`${dataURL}/events`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      expect(res.status).toBe(201);
    };
    const codex = "/home/u/.local/bin/codex";
    await post({
      type: "session.provisioning",
      session_id: s.id,
      actor: "session",
      payload: { step: "provider_ready", provider: "codex", harness_path: codex, harness_version: "0.172.0" },
    });
    await post({
      type: "harness.changed",
      actor: "router",
      payload: { harness: "codex", adapter: "codex", change: "updated", path: codex, version: "0.173.0", prev_path: codex, prev_version: "0.172.0" },
    });

    await page.goto(routerURL);
    await page.locator('[aria-label="Session list"]').getByText(name, { exact: true }).click();
    const banner = page.getByRole("status").filter({ hasText: "was updated to 0.173.0" });
    await expect(banner).toContainText("Codex (ChatGPT) was updated to 0.173.0");
    await expect(banner).toContainText("This session started on Codex (ChatGPT) 0.172.0");

    // The restart's own start (the fake provider: no harness recorded) is
    // the latest, so there's nothing left to compare.
    await Promise.all([
      page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith(`/sessions/${s.id}/bounce`) && r.ok()),
      banner.getByRole("button", { name: "Restart agent" }).click(),
    ]);
    await expect(banner).toHaveCount(0);
  });
});
