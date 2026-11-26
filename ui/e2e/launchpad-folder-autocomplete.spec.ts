import { mkdirSync, mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { test, expect } from "./fixtures";

/**
 * The Launchpad's folder pill completes a typed path like Finder's ⌘⇧G:
 * the rest of the best folder shows faded after the caret, Tab takes it
 * (with a "/" to keep going), and Enter picks what's in the field.
 */
test("folder pill: type part of a folder, Tab to complete, Enter to pick", async ({ page, routerURL }) => {
  const base = mkdtempSync(path.join(tmpdir(), "mads-ui-smoke-complete-"));
  const name = `autocomplete-target-${Date.now()}`;
  mkdirSync(path.join(base, name));
  mkdirSync(path.join(base, "other"));

  await page.goto(routerURL);
  await expect(page.getByLabel("Describe your goal")).toBeVisible();
  await page.getByRole("button", { name: /^folder/ }).click();

  const field = page.getByLabel("Folder path");
  await field.fill(`${base}/autocomplete-t`);
  await expect(page.getByTestId("path-ghost")).toHaveText(name.slice("autocomplete-t".length));

  await field.press("Tab");
  await expect(field).toHaveValue(`${base}/${name}/`);
  await field.press("Enter");

  const pill = page.getByRole("button", { name: /^folder/ });
  await expect(pill).toContainText(name);
  await expect(pill).toHaveAttribute("title", path.join(base, name));
});
