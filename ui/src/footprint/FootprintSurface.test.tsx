import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import {
  afterAll,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { FootprintDemoClient, fixtureFootprint } from "./demoClient";
import { FootprintSurface, FOOTPRINT_VIEW_KEY } from "./FootprintSurface";
import { formatBytes } from "./shared/format";

// happy-dom has no layout: give the canvas a size so the treemap draws.
const sizeProps = ["clientWidth", "clientHeight"] as const;
const saved = sizeProps.map((p) =>
  Object.getOwnPropertyDescriptor(HTMLElement.prototype, p),
);
beforeAll(() => {
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get: () => 1200,
  });
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get: () => 700,
  });
});
afterAll(() => {
  sizeProps.forEach(
    (p, i) =>
      saved[i] && Object.defineProperty(HTMLElement.prototype, p, saved[i]!),
  );
});
beforeEach(() => {
  localStorage.clear();
  localStorage.setItem(FOOTPRINT_VIEW_KEY, "storage");
});

const noEvents = () => () => {};

async function mount(client = new FootprintDemoClient()) {
  render(<FootprintSurface client={client} subscribe={noEvents} />);
  await screen.findByTestId("footprint-surface");
  await waitFor(() => expect(client.footprintRefreshCalls).toEqual([true]));
  return client;
}

function blocks(safety: string) {
  return [
    ...document.querySelectorAll<HTMLButtonElement>(
      `button[data-safety="${safety}"]`,
    ),
  ];
}

describe("FootprintSurface", () => {
  it("shows the header from the snapshot's totals", async () => {
    await mount();
    const fp = fixtureFootprint();
    expect(screen.getByTestId("footprint-hero").textContent).toContain(
      `${formatBytes(fp.totals.safe.bytes)}safe to clean up · ${fp.totals.safe.items} branches`,
    );
    expect(
      screen.getByRole("button", { name: /^Look first/ }).textContent,
    ).toContain(
      `${formatBytes(fp.totals.review.bytes)} · ${fp.totals.review.items}`,
    );
    expect(screen.getByRole("img", { name: /^Disk: Safe/ })).toBeTruthy();
  });

  it("legend chips toggle a class's dimming", async () => {
    await mount();
    const keep = screen.getByRole("button", { name: /^Keep/ });
    expect(keep.getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(keep);
    expect(keep.getAttribute("aria-pressed")).toBe("false");
    expect(blocks("keep")[0].className).toMatch(/dimmed/);
    expect(blocks("safe")[0].className).not.toMatch(/dimmed/);
  });

  it("keep blocks never select; safe and look-first blocks do", async () => {
    await mount();
    fireEvent.click(blocks("keep")[0]);
    expect(screen.queryByTestId("footprint-pill")).toBeNull();
    fireEvent.click(blocks("safe")[0]);
    fireEvent.click(blocks("review")[0]);
    expect(screen.getByTestId("footprint-pill").textContent).toMatch(
      /^2 selected/,
    );
    expect(blocks("review")[0].getAttribute("aria-pressed")).toBe("true");
  });

  it("a group's label selects its safe blocks only", async () => {
    await mount();
    const fp = fixtureFootprint();
    const ios = fp.repos[1].items.filter(
      (i) =>
        i.owner.session_name === "Android to iOS port" &&
        i.folder &&
        i.safety !== "checkout",
    );
    const safe = ios.filter((i) => i.safety === "safe");
    expect(ios.length).toBeGreaterThan(safe.length);
    fireEvent.click(
      screen.getByRole("button", {
        name: /^Select the Safe items of Android to iOS port/,
      }),
    );
    expect(screen.getByTestId("footprint-pill").textContent).toContain(
      `${safe.length} selected`,
    );
  });

  it("plans, confirms from the plan's wording, cleans up, toasts and re-reads", async () => {
    const client = await mount();
    const get = vi.spyOn(client, "getFootprint");
    const target = blocks("safe")[0];
    const id = target.dataset.id!;
    fireEvent.click(target);
    fireEvent.click(screen.getByRole("button", { name: "Clean up…" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(client.footprintCleanupCalls[0]).toEqual({
      plan: true,
      req: { mode: "remove", items: [id] },
    });
    expect(dialog.textContent).toMatch(
      /Removes 1 folder and 1 branch, freeing/,
    );
    expect(dialog.textContent).toContain(
      "kept 30 days, restore from Recently cleaned",
    );

    fireEvent.click(within(dialog).getByRole("button", { name: "Clean up" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(client.footprintCleanupCalls[1]).toEqual({
      plan: false,
      req: { mode: "remove", items: [id] },
    });
    expect(await screen.findByText(/^Cleaned up /)).toBeTruthy();
    expect(get).toHaveBeenCalled();
    await waitFor(() =>
      expect(
        document.querySelector(`button[data-id="${CSS.escape(id)}"]`),
      ).toBeNull(),
    );
    expect(screen.queryByTestId("footprint-pill")).toBeNull();
  });

  it("asks to confirm review items and warns about discarded work", async () => {
    const client = await mount();
    fireEvent.click(blocks("review")[0]);
    fireEvent.click(screen.getByRole("button", { name: "Clean up…" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(client.footprintCleanupCalls[0].req.confirm_review).toBe(true);
    expect(dialog.textContent).toMatch(
      /from Look-first branches will no longer be on any branch/,
    );
    expect(
      (
        within(dialog).getByRole("button", {
          name: "Clean up anyway",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });

  it("lists what the plan and the result skipped", async () => {
    const client = new FootprintDemoClient();
    await mount(client);
    const target = blocks("safe")[0];
    const id = target.dataset.id!;
    client.footprintPlanOutcome = {
      mode: "remove",
      actions: [],
      skipped: [{ id, reason: "a session started working in it" }],
      bytes: 0,
      folders: 0,
      branches: 0,
      discards: 0,
      repos: 0,
    };
    fireEvent.click(target);
    fireEvent.click(screen.getByRole("button", { name: "Clean up…" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain("Won't touch 1:");
    expect(dialog.textContent).toContain("a session started working in it");
    expect(
      (
        within(dialog).getByRole("button", {
          name: "Clean up",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    client.footprintPlanOutcome = undefined;
    client.footprintCleanupOutcome = {
      done: [],
      skipped: [{ id, reason: "it's locked now" }],
      bytes: 0,
    };
    fireEvent.click(screen.getByRole("button", { name: "Clean up…" }));
    fireEvent.click(
      within(await screen.findByRole("alertdialog")).getByRole("button", {
        name: "Clean up",
      }),
    );
    expect(await screen.findByText("Nothing was cleaned up")).toBeTruthy();
    expect(screen.getByText(/Skipped 1: .*it's locked now/)).toBeTruthy();
  });

  it("restores an archived branch from Recently cleaned", async () => {
    const client = new FootprintDemoClient();
    client.footprintArchive.push({
      repo: "/home/dev/repo/mads",
      branch: "old-idea",
      ref: "refs/mads/archive/2026-11-01/old-idea",
      tip: "abc",
      subject: "an old idea",
      archived_at: "2026-11-01T10:00:00Z",
      expires_at: "2026-12-01T10:00:00Z",
    });
    await mount(client);
    fireEvent.click(screen.getByRole("button", { name: "Recently cleaned" }));
    fireEvent.click(
      await screen.findByRole("button", { name: "Restore old-idea" }),
    );
    await waitFor(() =>
      expect(client.footprintRestoreCalls).toEqual([
        {
          repo: "/home/dev/repo/mads",
          ref: "refs/mads/archive/2026-11-01/old-idea",
        },
      ]),
    );
    expect(await screen.findByText("Restored old-idea")).toBeTruthy();
  });

  it("opens a group's side sheet with its actions", async () => {
    const client = await mount();
    fireEvent.click(screen.getByRole("button", { name: "Open Not mads" }));
    const sheet = screen.getByRole("complementary", { name: "Not mads" });
    expect(
      within(sheet).getAllByTestId("evidence-dots").length,
    ).toBeGreaterThan(3);
    fireEvent.click(
      within(sheet).getByRole("button", { name: /^Clear test output/ }),
    );
    await screen.findByRole("alertdialog");
    expect(client.footprintCleanupCalls[0].req.mode).toBe("clear_artifacts");
  });

  it("reaches a repo's main-folder test output for clearing", async () => {
    const client = await mount();
    fireEvent.click(screen.getByRole("button", { name: /^chromaconscious/ }));
    const sheet = screen.getByRole("complementary");
    expect(sheet.textContent).toMatch(
      /Main folder \(main\) · test output 44 MB/,
    );
    fireEvent.click(within(sheet).getByRole("button", { name: "Clear" }));
    await screen.findByRole("alertdialog");
    expect(client.footprintCleanupCalls[0].req).toEqual({
      mode: "clear_artifacts",
      items: ["/home/dev/repo/chromaconscious#main"],
    });
  });

  it("shows a hover card for a block", async () => {
    await mount();
    fireEvent.mouseMove(blocks("keep")[0], { clientX: 100, clientY: 100 });
    const card = screen.getByTestId("footprint-hover-card");
    expect(card.textContent).toContain("Keep");
    expect(within(card).getByTestId("evidence-dots")).toBeTruthy();
    fireEvent.mouseLeave(blocks("keep")[0]);
    expect(screen.queryByTestId("footprint-hover-card")).toBeNull();
  });

  it("switches to History and remembers the choice", async () => {
    await mount();
    fireEvent.click(screen.getByRole("radio", { name: "History" }));
    expect(screen.getByTestId("footprint-history")).toBeTruthy();
    expect(localStorage.getItem(FOOTPRINT_VIEW_KEY)).toBe("history");
  });

  it("says when a repo couldn't fetch", async () => {
    const fp = fixtureFootprint();
    fp.repos[0].central.fetch_error = "could not resolve host";
    await mount(new FootprintDemoClient(fp));
    const fresh = screen.getByTestId("footprint-freshness");
    expect(fresh.textContent).toContain("1 couldn't fetch");
    expect(
      within(fresh).getByRole("tooltip", { hidden: true }).textContent,
    ).toContain("mads: couldn't fetch (could not resolve host)");
  });

  it("moves focus between blocks with the arrow keys", async () => {
    await mount();
    const first = document.querySelector<HTMLButtonElement>(
      'button[data-idx="0"]',
    )!;
    act(() => first.focus());
    fireEvent.keyDown(first, { key: "ArrowDown" });
    expect(document.activeElement).not.toBe(first);
    expect((document.activeElement as HTMLElement).dataset.idx).toBeDefined();
  });
});
