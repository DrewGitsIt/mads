import { test, expect } from "./fixtures";
import { setConfig } from "./lib/seed";
import { apiFetch } from "./lib/auth";

/**
 * The Launchpad's Persona and Model pickers (docs/mockups/launchpad-pills-v2.html
 * §3–4): a search field once a menu is long, and Settings' Providers card
 * deciding what the model picker shows. The vitest suites cover the rules
 * (thresholds, keys, defaults that stay listed); these are the two journeys.
 */
test.describe("Launchpad pickers", () => {
  test.describe.configure({ mode: "serial" });

  test("persona search: type part of a name, Enter picks it", async ({ page, routerURL }) => {
    const stamp = Date.now();
    // Enough personas for the menu to get its search field.
    for (const role of ["planner", "tester", "writer", "researcher", "librarian", "triager"]) {
      const res = await apiFetch(`${routerURL}/agents`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: `e2e-${role}-${stamp}`, prompt: `You are a ${role}.`, description: `Does ${role} work` }),
      });
      expect(res.ok, `create persona ${role}: ${res.status}`).toBeTruthy();
    }

    await page.goto(routerURL);
    await page.getByRole("button", { name: /^persona / }).click();
    const search = page.getByRole("searchbox", { name: "Search personas" });
    await expect(search).toBeFocused();
    await expect(page.getByText("Does librarian work")).toBeVisible();

    await search.fill(`librarian-${stamp}`);
    await search.press("Enter");
    await expect(page.getByRole("button", { name: new RegExp(`^persona e2e-librarian-${stamp}`) })).toBeVisible();
  });

  test("hide a model in Settings › Providers; the model picker leaves it out", async ({ page, routerURL }) => {
    await setConfig(routerURL, { hidden_providers: [], hidden_models: {} });
    try {
      await page.goto(routerURL);
      await page.getByRole("button", { name: /^model / }).click();
      const menu = page.locator("[data-popover-open]");
      await expect(menu.getByRole("button", { name: "Fake Smart" })).toBeVisible();
      // The smoke's real harnesses have no binaries: left out, and said so.
      await expect(menu.getByText("Claude Code", { exact: true })).toHaveCount(0);
      await expect(page.getByTestId("model-menu-footer")).toContainText("Claude Code (not installed)");

      await page.getByRole("button", { name: /Choose which providers and models appear/ }).click();
      const fake = page.locator('[data-provider="fake"]');
      await fake.getByRole("button", { name: /2 models/ }).click();
      await page.getByTestId("provider-models-fake").getByRole("button", { name: "Fake Smart" }).click();
      await expect(fake.getByRole("button", { name: /1 of 2 models/ })).toBeVisible();
      const bar = page.getByRole("region", { name: "Unsaved changes" });
      await Promise.all([
        page.waitForResponse((r) => r.request().method() === "PUT" && r.url().endsWith("/config")),
        bar.getByRole("button", { name: /^Save/ }).click(),
      ]);

      await page.goto(routerURL);
      await page.getByRole("button", { name: /^model / }).click();
      await expect(menu.getByRole("button", { name: "Fake Fast" })).toBeVisible();
      await expect(menu.getByRole("button", { name: "Fake Smart" })).toHaveCount(0);
      await expect(page.getByTestId("model-menu-footer")).toContainText("1 hidden model");
    } finally {
      await setConfig(routerURL, { hidden_providers: [], hidden_models: {} });
    }
  });
});
