import { test, expect } from "./fixtures";

test("settings journey: appearance persists, preflight reports live data service", async ({
  page,
  routerURL,
}) => {
  await page.goto(routerURL);
  await page.getByRole("button", { name: "Settings" }).click();

  const palette = page.getByRole("radiogroup", { name: "Palette" });
  const theme = page.getByRole("radiogroup", { name: "Theme" });

  // The palette filter opens on the saved palette's tone (Clay, Warm), and
  // Space is Cool: show All first.
  await page.getByRole("group", { name: "Filter palettes" }).getByRole("button", { name: "All" }).click();
  await Promise.all([
    page.waitForResponse((r) => r.request().method() === "PUT" && r.url().endsWith("/config")),
    palette.getByRole("radio", { name: "Space" }).click(),
  ]);
  await Promise.all([
    page.waitForResponse((r) => r.request().method() === "PUT" && r.url().endsWith("/config")),
    theme.getByRole("radio", { name: "Light" }).click(),
  ]);

  const html = page.locator("html");
  await expect(html).toHaveAttribute("data-palette", "space");
  await expect(html).toHaveAttribute("data-theme", "light");

  // App.tsx applies the fetched config's theme/palette on boot (before any
  // navigation) — reload and check the root attributes directly, proving
  // the PUT /config round-trip persisted rather than just in-memory state.
  await page.reload();
  await expect(html).toHaveAttribute("data-palette", "space");
  await expect(html).toHaveAttribute("data-theme", "light");

  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "System" }).click();

  // The Router wires the real preflight.New checker (not StubChecker —
  // services/router/main.go), so GET /preflight genuinely checks the live
  // Data Service. Its check id is "data_service"; the row reads "Data service".
  const dataServiceRow = page.locator('li[data-preflight-check="data_service"]');
  await expect(dataServiceRow).toBeVisible();
  await expect(dataServiceRow).toContainText("✓");
  await expect(dataServiceRow).toContainText("Data service");
});

// One save bar for the page: draft edits wait for it, while live controls
// (theme) persist only their own field and never commit the draft with them.
test("settings journey: live theme change doesn't commit an unsaved Editor edit", async ({
  page,
  routerURL,
}) => {
  const getConfig = async () => (await page.request.get(`${routerURL}/config`)).json();
  const isConfigPut = (r: { request(): { method(): string }; url(): string }) =>
    r.request().method() === "PUT" && r.url().endsWith("/config");

  await page.goto(routerURL);
  await page.getByRole("button", { name: "Settings" }).click();

  const editor = page.getByLabel("Open files with");
  const bar = page.getByRole("region", { name: "Unsaved changes" });
  await expect(bar).toHaveCount(0);

  await editor.fill("code -g");
  await expect(bar).toBeVisible();
  await expect(bar).toContainText("1 setting");

  const html = page.locator("html");
  const nextTheme = (await html.getAttribute("data-theme")) === "light" ? "Dark" : "Light";
  await Promise.all([
    page.waitForResponse(isConfigPut),
    page.getByRole("radiogroup", { name: "Theme" }).getByRole("radio", { name: nextTheme }).click(),
  ]);
  await expect(bar).toContainText("1 setting");

  const afterTheme = await getConfig();
  expect(afterTheme.theme).toBe(nextTheme.toLowerCase());
  expect(afterTheme.editor_command ?? "").not.toBe("code -g");

  await Promise.all([page.waitForResponse(isConfigPut), bar.getByRole("button", { name: "Save" }).click()]);
  await expect(bar).toHaveCount(0);

  await page.reload();
  await expect(html).toHaveAttribute("data-theme", nextTheme.toLowerCase());
  await page.getByRole("button", { name: "Settings" }).click();
  await expect(page.getByLabel("Open files with")).toHaveValue("code -g");

  // Leave the shared backend as found for later specs.
  await page.getByLabel("Open files with").fill("");
  await Promise.all([page.waitForResponse(isConfigPut), bar.getByRole("button", { name: "Save" }).click()]);
});

test("settings: the save bar coming and going doesn't move the page", async ({ page, routerURL }) => {
  await page.goto(routerURL);
  // The health check is the slowest late loader: the Router runs every
  // provider's version probe in turn, and a Python-started harness
  // (hermes-acp) alone takes a few hundred ms. Wait for it explicitly — the
  // settle poll below compares immediately on its first try, so it can't
  // tell "settled" from "the response hasn't arrived yet".
  const preflight = page.waitForResponse((r) => new URL(r.url()).pathname === "/preflight" && r.ok());
  await page.getByRole("button", { name: "Settings" }).click();
  const profiles = page.locator("section#profiles");
  await profiles.waitFor();
  await preflight;
  // The Settings scroll column: the nearest scrolling ancestor of a section.
  const measure = () =>
    profiles.evaluate((el) => {
      let n = el.parentElement;
      while (n && getComputedStyle(n).overflowY !== "auto") n = n.parentElement;
      return { top: Math.round(n!.scrollTop), height: n!.scrollHeight };
    });
  // Let late-loading sections (health check, providers) finish growing the
  // page first, or the baseline is taken from a page still filling in.
  let settled = await measure();
  await expect
    .poll(async () => {
      const now = await measure();
      const same = now.height === settled.height;
      settled = now;
      return same;
    }, { intervals: [500] })
    .toBe(true);
  // Pinned to the bottom is the worst case: a page that shrinks clamps scrollTop.
  await profiles.evaluate((el) => {
    let n = el.parentElement;
    while (n && getComputedStyle(n).overflowY !== "auto") n = n.parentElement;
    n!.scrollTo(0, n!.scrollHeight);
  });
  const before = await measure();

  await page.locator("#log-retention-days").focus({ preventScroll: true } as never);
  await page.keyboard.press("ArrowUp");
  const discard = page.getByRole("button", { name: "Discard" });
  await expect(discard).toBeVisible();
  expect(await measure()).toEqual(before);

  await discard.click();
  await expect(discard).toHaveCount(0);
  expect(await measure()).toEqual(before);
});

// Settings › Agents & models › Installed agents: the Router's live harness
// inventory. The shared topology's stand-in dir is empty, so every harness
// mads drives is listed as not installed; Rescan round-trips.
test("settings journey: installed agents card lists harnesses and rescans", async ({ page, routerURL }) => {
  await page.goto(routerURL);
  await page.getByRole("button", { name: "Settings" }).click();
  await page.getByRole("button", { name: "Agents & models" }).click();

  const card = page.locator("#harnesses-card");
  await expect(card).toBeVisible();
  // agy is the Antigravity CLI's catalog id (its adapter is "antigravity").
  for (const id of ["agy", "claude-code", "codex", "goose", "hermes", "kiro-cli"]) {
    await expect(card.locator(`[data-harness="${id}"]`)).toContainText("not installed");
  }
  await Promise.all([
    page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/harnesses/rescan") && r.ok()),
    card.getByTestId("harnesses-rescan").click(),
  ]);
  await expect(card.locator('[data-harness="codex"]')).toContainText("not installed");
});
