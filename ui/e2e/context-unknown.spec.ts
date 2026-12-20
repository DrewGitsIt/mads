import { test, expect } from "./fixtures";
import { CONTEXT_UNKNOWN_PROMPT, CONTEXT_UNKNOWN_REPLY } from "./lib/sessionScenario";
import { createSession, pollTranscriptContains, sendChatMessage } from "./lib/seed";

const COMPOSER = "Message the agent — @ to mention, / for commands";

// A turn that reports no measured occupancy (claude-code's errored-turn
// result line: only the billing aggregate, 5.9M against a 1M window) shows
// the context as unknown everywhere — the dock rim and the /usage card — and
// never a figure summed from the billing fields, nor a Compact offer.
test("context: a turn without measured occupancy reads unknown % context, never the aggregate", async ({ page, routerURL }) => {
  const name = `e2e context unknown ${Date.now()}`;
  const { id } = await createSession(routerURL, { name, provider: "fake", isolation: "current_dir" });

  await page.goto(routerURL);
  await page.locator('[aria-label="Session list"]').getByText(name, { exact: true }).click();
  await expect(page.locator('[title="Rename session"]')).toHaveText(name);
  const rim = page.getByTestId("context-meter");
  const label = page.getByTestId("context-label");

  // A measured turn first: the rim shows a real figure.
  await sendChatMessage(routerURL, id, "echo context known");
  await pollTranscriptContains(routerURL, id, "you said context known");
  await expect(rim).not.toHaveAttribute("data-tone", "unknown");
  await rim.hover();
  await expect(label).toHaveText(/ \/ 200k · \d+% context$/);

  // The errored turn: aggregate only.
  await sendChatMessage(routerURL, id, CONTEXT_UNKNOWN_PROMPT);
  await pollTranscriptContains(routerURL, id, CONTEXT_UNKNOWN_REPLY);
  await expect(rim).toHaveAttribute("data-tone", "unknown");
  await expect(rim).not.toHaveAttribute("data-pinned", /.*/);
  await rim.hover();
  await expect(label).toHaveText("unknown % context");
  await expect(label).toHaveCSS("opacity", "1");
  await expect(page.getByRole("button", { name: "Compact", exact: true })).toHaveCount(0);
  const box = (await rim.boundingBox())!;
  await page.screenshot({
    path: "test-results/context-unknown-rim.png",
    clip: { x: box.x, y: box.y - 40, width: box.width, height: 60 },
  });

  // The /usage card says the same, with no Compact now.
  const input = page.getByPlaceholder(COMPOSER);
  await input.fill("/usage");
  await input.press("Enter");
  const card = page.getByTestId("usage-card");
  await expect(card.getByRole("heading", { name: "Context" })).toBeVisible();
  // The Context row is the grey bar and the label alone. (Tokens · session
  // rightly shows the 5.9M: it is the billing total, not occupancy.)
  const contextRow = card.locator("div", { has: page.getByRole("img", { name: "Context used: unknown" }) }).last();
  await expect(contextRow).toHaveText("unknown % context");
  await expect(card.getByRole("button", { name: "Compact now" })).toHaveCount(0);
  await card.screenshot({ path: "test-results/context-unknown-usage.png" });
});
