import { test, expect } from "./fixtures";
import { createSessionNoSpawn } from "./lib/seed";

test("sessions journey: hero goal opens the conversation and gets a reply", async ({ page, routerURL }) => {
  await page.goto(routerURL);

  const token = `${Date.now()}`;
  const goal = `echo hero journey ${token}`;
  await page.getByLabel("Describe your goal").fill(goal);
  await page.getByRole("button", { name: "Start session" }).click();

  // No rail click — creating from the hero lands directly in the conversation,
  // with the goal itself sent as the session's first message.
  await expect(page.getByPlaceholder("Message the agent — @ to mention, / for commands")).toBeVisible();
  // The goal text also appears in the rail entry and the header's editable
  // name button — neither is a <p>, so scoping to the transcript's message
  // paragraphs is what keeps this unambiguous (goal is also the derived
  // session name).
  const transcript = page.locator("#workspace-panel-conversation p");
  await expect(transcript.filter({ hasText: goal })).toBeVisible();
  await expect(page.getByText(`you said hero journey ${token}`)).toBeVisible();

  const rail = page.locator('[aria-label="Session list"]');
  // getByText resolves to the smallest matching element (the name span) —
  // the row is itself a role="button" whose computed accessible name also
  // folds in its nested "⋯ actions" trigger, so a role query here would be
  // ambiguous (see the third test's identical note).
  await expect(rail.getByText(goal, { exact: true })).toBeVisible();

  // Terminal round trip still works; history (the goal message) survives it.
  // Into terminal from the composer's + menu (View), back through the dock's
  // leading Chat segment.
  await page.getByRole("button", { name: "Input options" }).click();
  await page.getByRole("group", { name: "View" }).getByRole("button", { name: /Terminal/ }).click();
  await expect(page.locator('[data-testid="terminal-view"]')).toBeVisible();
  const dock = page.locator('[data-testid="session-dock"]');
  await expect(dock).toHaveAttribute("data-mode", "terminal");
  await dock.getByRole("button", { name: "Chat", exact: true }).click();
  await expect(transcript.filter({ hasText: goal })).toBeVisible();
  await expect(dock).toHaveAttribute("data-mode", "chat");

  // "+ New session" clears the open workspace back to the Launchpad (the
  // dedicated "Back to Launchpad" button no longer exists).
  await page.getByRole("button", { name: "New session" }).click();
  await expect(page.getByLabel("Describe your goal")).toBeVisible();
});

test("sessions journey: agent replies to a composer message", async ({ page, routerURL }) => {
  await page.goto(routerURL);

  const goal = `e2e reply journey ${Date.now()}`;
  await page.getByLabel("Describe your goal").fill(goal);
  await page.getByRole("button", { name: "Start session" }).click();

  // Already open — creating from the hero auto-opens the conversation, and
  // the goal itself is in flight as the session's first message. Wait for it
  // to land before typing a follow-up, so the auto-send's own textarea-clear
  // doesn't race with (and wipe out) what we're about to type.
  await expect(page.getByPlaceholder("Message the agent — @ to mention, / for commands")).toBeVisible();
  // Scoped to the transcript's message paragraphs — the goal is also the
  // derived session name, so it appears again (unscoped) in the rail and header.
  await expect(page.locator("#workspace-panel-conversation p").filter({ hasText: goal })).toBeVisible();

  const token = `${Date.now()}`;
  const composer = page.getByPlaceholder("Message the agent — @ to mention, / for commands");
  // "echo slowly" paces the fake provider's reply word-by-word (250ms/chunk,
  // providers/fake/fake.go) so the working indicator has an observable
  // in-flight window — no second send anywhere in this arc.
  await composer.fill(`echo slowly ${token}`);
  // Queue if the goal's own turn is still finishing — it goes out right after.
  await page.getByRole("button", { name: /^(Send|Queue)$/ }).click();

  // Scoped to the transcript: until the send settles, the composer still
  // holds the same text, and an unscoped getByText matches both.
  await expect(page.getByTestId("conversation-stream").getByText(`echo slowly ${token}`)).toBeVisible();
  await expect(composer).toHaveValue("");
  await expect(page.getByRole("status", { name: /Working…|Using / })).toBeVisible();
  await expect(page.getByText(`you said ${token}`)).toBeVisible();
  await expect(page.getByRole("status", { name: /Working…|Using / })).not.toBeVisible();
});

test("sessions journey: sleep, wake affordance, delete", async ({ page, routerURL }) => {
  await page.goto(routerURL);

  const goal = `e2e lifecycle journey ${Date.now()}`;
  await page.getByLabel("Describe your goal").fill(goal);
  const [createResponse] = await Promise.all([
    page.waitForResponse((res) => res.request().method() === "POST" && res.url().includes("/sessions")),
    page.getByRole("button", { name: "Start session" }).click(),
  ]);
  const sessionId: string = (await createResponse.json()).session.id;
  // Deleting unmounts SessionWorkspace, but its SSE subscription can still
  // be live when the backend's own session.deleted event arrives, firing
  // one last refetchSession() against a session that's already gone — a
  // real, expected race (same class as fixtures.ts's documented Composer
  // 404 case), not a bug this journey should chase.
  page.allowStatus(sessionId);

  const rail = page.locator('[aria-label="Session list"]');
  // getByText resolves to the smallest matching element (the name span), so
  // this stays unambiguous next to the card's own action buttons —
  // rail.getByRole("button", { name: goal }) would match those too.
  const sessionRow = rail.getByText(goal, { exact: true });
  const sessionCard = sessionRow.locator('xpath=ancestor::div[@role="button"][1]');
  // Already open — creating from the hero auto-opens the conversation.
  await expect(page.getByLabel("Workspace actions")).toBeVisible();

  // Sleep: live child terminates, session goes inactive, summary job runs.
  await page.getByLabel("Workspace actions").click();

  // All three lifecycle actions are always visible in the kebab — while the
  // session is still active, Wake renders disabled with an inline reason
  // instead of being hidden (discovery beats minimalism).
  // Scoped to the open menu's own list: other sessions elsewhere on the page
  // (created by e2e tests running in parallel against the same backend) also
  // render their own buttons (and, once, a "Sleep ..." rail affordance), which
  // an unscoped substring/regex query could also match.
  const kebabList = page.getByRole("list");
  await expect(page.getByRole("button", { name: "Sleep now", exact: true })).toBeEnabled();
  // Delete is NOT disabled here any more: the router terminates the session as
  // part of the delete, so the warning belongs in the confirm dialog rather
  // than in a dead menu item that pre-empts it.
  const deleteWhileActive = kebabList.getByRole("button", { name: /Delete/ });
  await expect(deleteWhileActive).toBeEnabled();
  const wakeWhileActive = kebabList.getByRole("button", { name: /Wake now/ });
  await expect(wakeWhileActive).toBeDisabled();
  await expect(wakeWhileActive).toContainText("Already awake");

  // The live session's dialog names it and carries the verb the delete will
  // actually perform. Whether the first turn is still in flight decides
  // between "Stop and delete" and "Close and delete" — both are the point,
  // which is that a live session's button no longer reads a bare "Delete".
  await deleteWhileActive.click();
  const liveDialog = page.getByRole("alertdialog");
  await expect(liveDialog).toContainText(`Delete “${goal}”?`);
  await expect(
    liveDialog.getByRole("button", { name: /^(Close|Stop) and delete$/ }),
  ).toBeVisible();
  await liveDialog.getByText("Cancel", { exact: true }).click();
  await expect(liveDialog).toHaveCount(0);

  await page.getByLabel("Workspace actions").click();
  await page.getByRole("button", { name: "Sleep now", exact: true }).click();

  // Rail repaints live, no reload, scoped to THIS card, which other e2e tests
  // running in parallel against the same backend cannot disturb. The list's
  // own belief is read off its data-activity, and the status line says it:
  // asleep reads "Sleeping" where awake reads "Idle".
  await expect(sessionCard).toHaveAttribute("data-activity", "inactive");
  await expect(sessionCard.getByRole("status")).toContainText("Sleeping");
  await page.getByLabel("Workspace actions").click();
  await expect(page.getByRole("button", { name: "Wake now", exact: true })).toBeEnabled();
  // Sleep stays enabled even while inactive ("honest Close", 495afa4): the
  // activity record can drift from the real child state, so Sleep is always
  // offered and the server treats an already-inactive sleep as a no-op.
  const sleepWhileInactive = kebabList.getByRole("button", { name: /Sleep now/ });
  await expect(sleepWhileInactive).toBeVisible();
  await expect(sleepWhileInactive).toBeEnabled();

  // Wake is reachable here (menu item present, wired to
  // routerClient.resumeSession — covered by SessionWorkspace.test.tsx and
  // the router-level TestResumeSession), but isn't clicked-to-success in
  // this journey: the "fake" provider's session history is in-process
  // memory only (providers/fake/fake.go), so a real terminated child can
  // never actually resume once its process is gone — TestResumeUnknownRef
  // and TestResumeSession's own comment (services/router/internal/api/
  // api_test.go) document this as deliberate, pre-existing behavior, not
  // something this journey should paper over. The menu is already open
  // from the assertions above, so Delete is clicked directly.
  await page.getByRole("button", { name: "Delete", exact: true }).click();

  const dialog = page.getByRole("alertdialog");
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText(`Delete “${goal}”?`);
  await expect(dialog).toContainText("Sleeping");
  await expect(dialog).toContainText("event log survive");

  await dialog.getByText("Cancel", { exact: true }).click();
  await expect(dialog).toHaveCount(0);
  await expect(sessionRow).toBeVisible();

  // Delete-from-rail: back at the Launchpad ("+ New session" clears the open
  // workspace), the same shared confirm dialog is reachable from the rail
  // row's 🗑 button (aria-label "Archive <name>").
  await page.getByRole("button", { name: "New session" }).click();
  await expect(page.getByLabel("Describe your goal")).toBeVisible();

  // The action cluster hangs outside the card and is inert until the row is
  // hovered (or focused) — that hover is what gives it its position:fixed
  // coordinates, and until it has them the stylesheet keeps it transparent
  // and pointer-events:none. Clicking it therefore has to start the way a
  // real pointer does: on the card. Without this, Playwright's actionability
  // check never moves the mouse, so the cluster never anchors and the click
  // hit-tests straight through to the card's own status line.
  await sessionCard.hover();
  await rail.getByLabel(`Archive ${goal}`).click();

  const railDialog = page.getByRole("alertdialog");
  await expect(railDialog).toBeVisible();
  await expect(railDialog).toContainText("event log survive");
  await railDialog.getByRole("button", { name: "Delete", exact: true }).click();

  await expect(sessionRow).toHaveCount(0);
});

/**
 * Polls getCount() until it has reached at least minCount and hasn't
 * changed for quietMs — waits for one SSE event's GET /sessions to have been
 * issued without hard-coding when it goes out (the shared sessions store
 * debounces refetches, router/sessionsStore.ts).
 */
async function waitForRequestBatch(
  getCount: () => number,
  minCount: number,
  quietMs = 300,
  timeoutMs = 10_000,
): Promise<number> {
  const deadline = Date.now() + timeoutMs;
  let last = -1;
  let lastChange = Date.now();
  while (Date.now() < deadline) {
    const current = getCount();
    if (current !== last) {
      last = current;
      lastChange = Date.now();
    } else if (current >= minCount && Date.now() - lastChange >= quietMs) {
      return current;
    }
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error(`waitForRequestBatch: never reached ${minCount} and stabilized (last=${last})`);
}

test("sessions journey: sleep survives an out-of-order rail refetch", async ({ page, routerURL }) => {
  // The stale-rail defect: an unrelated refetch already in flight when the
  // sleep lands captured the still-active snapshot, and once refetches could
  // overlap, it could resolve last and overwrite the correct "inactive" with
  // nothing left to fix it ("stays stale... until the whole UI is
  // restarted"). The shared sessions store (router/sessionsStore.ts) is
  // single-flight: the sleep's event, arriving mid-fetch, issues no second
  // GET but buys exactly one follow-up after the in-flight one lands, so the
  // fresh snapshot is always the last word. This holds the in-flight GET
  // deterministically instead of hoping to catch the window on timing luck.
  const dataURL = process.env.MADS_DATA_URL!;

  await page.goto(routerURL);

  const goal = `e2e race journey ${Date.now()}`;
  await page.getByLabel("Describe your goal").fill(goal);
  const [createResponse] = await Promise.all([
    page.waitForResponse((res) => res.request().method() === "POST" && res.url().includes("/sessions")),
    page.getByRole("button", { name: "Start session" }).click(),
  ]);
  const sessionId: string = (await createResponse.json()).session.id;
  // Closing terminates the child; ConversationTab's still-mounted live-output
  // SSE subscription then 404s against the now-childless session — same
  // expected race as the "close, resume affordance, delete" journey's own
  // allowStatus(sessionId) call.
  page.allowStatus(sessionId);
  await expect(page.getByPlaceholder("Message the agent — @ to mention, / for commands")).toBeVisible();

  const rail = page.locator('[aria-label="Session list"]');
  const sessionRow = rail.getByText(goal, { exact: true });
  await expect(sessionRow).toBeVisible();
  // "Went inactive" is read off this card's data-activity, the list's own
  // belief, rather than its status line text.
  const sessionCard = sessionRow.locator('xpath=ancestor::div[@role="button"][1]');

  // Hold every GET /sessions response instead of letting it land — captured
  // in issue order, released under this test's control below.
  const held: { fulfill: () => Promise<void> }[] = [];
  await page.route("**/sessions", async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const response = await route.fetch();
    held.push({ fulfill: () => route.fulfill({ response }) });
  });

  // A: an unrelated session.created (a second, never-opened session) while
  // ours is still active — one held GET for the whole window, however many
  // components read the list, carrying the still-active snapshot.
  await createSessionNoSpawn(dataURL, { name: `unrelated ${Date.now()}`, provider: "fake" });
  expect(await waitForRequestBatch(() => held.length, 1)).toBe(1);

  // Sleep the session while A is held: single-flight, so no second GET goes
  // out, however long we wait.
  await Promise.all([
    page.waitForResponse(
      (res) => res.request().method() === "POST" && res.url().includes(`/sessions/${sessionId}/terminate`),
    ),
    (async () => {
      await page.getByLabel("Workspace actions").click();
      await page.getByRole("button", { name: "Sleep now", exact: true }).click();
    })(),
  ]);
  await page.waitForTimeout(1_000);
  expect(held.length).toBe(1);

  // Release A (stale). The store's follow-up GET then goes out on its own,
  // capturing the post-sleep snapshot.
  await held[0].fulfill();
  await expect.poll(() => held.length).toBe(2);
  await held[1].fulfill();
  await expect(sessionCard).toHaveAttribute("data-activity", "inactive");

  // And it stays that way: nothing further overwrites it.
  await page.waitForTimeout(1_000);
  for (const h of held.slice(2)) await h.fulfill();
  await expect(sessionCard).toHaveAttribute("data-activity", "inactive");
});

test("sessions journey: sending a message wakes a dormant session", async ({ page, routerURL }) => {
  const dataURL = process.env.MADS_DATA_URL!;
  const name = `e2e wake journey ${Date.now()}`;
  const session = await createSessionNoSpawn(dataURL, { name, provider: "fake" });
  // ConversationTab opens its live-output SSE subscription (GET /output) on
  // mount regardless of activity, independent of the composer's own
  // wake-on-send path — for a session with no child yet, that first
  // connection attempt 404s until the send below wakes it. Same class of
  // expected race as the "close, resume affordance, delete" journey's own
  // allowStatus(sessionId) call.
  page.allowStatus(session.id);

  await page.goto(routerURL);
  const rail = page.locator('[aria-label="Session list"]');
  await rail.getByText(name, { exact: true }).click();

  const composer = page.getByPlaceholder("Message the agent — @ to mention, / for commands");
  await expect(composer).toBeVisible();
  const token = `${Date.now()}`;
  await composer.fill(`echo ${token}`);

  const [sendResponse] = await Promise.all([
    page.waitForResponse(
      (res) => res.request().method() === "POST" && res.url().includes(`/sessions/${session.id}/messages`),
    ),
    page.getByRole("button", { name: /^(Send|Queue)$/ }).click(),
  ]);
  expect(sendResponse.status()).toBe(202);

  await expect(page.getByText(`echo ${token}`)).toBeVisible();
  await expect(page.getByText(`you said ${token}`)).toBeVisible();
});
