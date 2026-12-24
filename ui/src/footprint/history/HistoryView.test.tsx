import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { FakeRouterClient } from "../../router/fixtures";
import type { Footprint } from "../../router/types";
import fixture from "../fixtures/footprint.fixture.json";
import { HistoryView } from "./HistoryView";

const fp = fixture as unknown as Footprint;
const la = fp.repos.find((r) => r.name === "learnanywhere")!;

function setup(initialOpen?: string) {
  const client = new FakeRouterClient();
  client.compareOutcome = async (_repo, a, b) => ({
    a,
    b,
    only_a: 14,
    only_b: 82,
    shared: 3,
    part_at: "2026-09-24T14:48:12.000Z",
  });
  const utils = render(
    <HistoryView footprint={fp} client={client} initialOpen={initialOpen} />,
  );
  return { client, ...utils };
}

const lane = (name: string) =>
  document.querySelector(
    `[data-testid=history-lane][data-repo="${name}"]`,
  ) as HTMLElement;
const tipOf = (branch: string) =>
  document.querySelector(
    `[data-branch="${CSS.escape(branch)}"]`,
  ) as SVGGElement;
const flush = () => act(async () => {});

describe("HistoryView", () => {
  it("renders a lane per repo, mads unfolded by default with the old branches folded", () => {
    setup();
    expect(screen.getAllByTestId("history-lane")).toHaveLength(fp.repos.length);
    expect(within(lane("mads")).getByTestId("history-tree")).toBeTruthy();
    expect(
      within(lane("mads")).getByText("▸ 95 from before the rewrite"),
    ).toBeTruthy();
    expect(
      within(lane("learnanywhere")).getByTestId("history-mini"),
    ).toBeTruthy();
    expect(screen.getAllByTestId("history-tree")).toHaveLength(1);
    expect(screen.getByTestId("history-keys")).toBeTruthy();
  });

  it("unfolds the old branches and folds them back", () => {
    setup();
    fireEvent.click(screen.getByText("▸ 95 from before the rewrite"));
    expect(screen.getByText("▾ fold old branches")).toBeTruthy();
    expect(screen.getByText("usage-account-limits · 45")).toBeTruthy();
    fireEvent.click(screen.getByText("▾ fold old branches"));
    expect(screen.getByText("▸ 95 from before the rewrite")).toBeTruthy();
  });

  it("clicking a lane name unfolds it (one at a time) and folds it again", () => {
    setup();
    fireEvent.click(
      within(lane("learnanywhere")).getByRole("button", {
        name: /learnanywhere/,
      }),
    );
    expect(
      within(lane("learnanywhere")).getByTestId("history-tree"),
    ).toBeTruthy();
    expect(within(lane("mads")).queryByTestId("history-tree")).toBeNull();
    expect(screen.getByText("⌂ ios-port · 23")).toBeTruthy();
    fireEvent.click(
      within(lane("learnanywhere")).getByRole("button", {
        name: /learnanywhere/,
      }),
    );
    expect(screen.queryByTestId("history-tree")).toBeNull();
  });

  it("picks A then B, compares through the client and shows the counts", async () => {
    const { client } = setup("learnanywhere");
    fireEvent.click(tipOf("ci-pipeline"));
    expect(screen.getByTestId("compare-a").textContent).toContain(
      "ci-pipeline",
    );
    expect(screen.getByText("pick B")).toBeTruthy();
    expect(client.footprintCompareCalls).toHaveLength(0);
    fireEvent.click(tipOf("ios-port"));
    await flush();
    expect(client.footprintCompareCalls).toEqual([
      { repo: la.path, a: "ci-pipeline", b: "ios-port" },
    ]);
    const counts = screen.getByTestId("compare-counts").textContent!;
    expect(counts).toContain("14 only in A");
    expect(counts).toContain("3 shared");
    expect(counts).toContain("82 only in B");
    expect(
      screen.getByText(/counts exclude main's history/).textContent,
    ).toMatch(/^part /);
    expect(screen.getByText("part here")).toBeTruthy();
    expect(tipOf("ci-pipeline").getAttribute("aria-pressed")).toBe("true");
    // Unrelated branches dim.
    expect(tipOf("backup-pre-hprof-rewrite").getAttribute("class")).toMatch(
      /dim/,
    );
  });

  it("a third click starts over with A; clicking empty space clears", async () => {
    setup("learnanywhere");
    fireEvent.click(tipOf("ci-pipeline"));
    fireEvent.click(tipOf("ios-port"));
    await flush();
    fireEvent.click(tipOf("backup-pre-hprof-rewrite"));
    await flush();
    expect(screen.getByTestId("compare-a").textContent).toContain(
      "backup-pre-hprof-rewrite",
    );
    expect(screen.queryByTestId("compare-b")).toBeNull();
    fireEvent.click(screen.getByTestId("history-tree"));
    expect(screen.queryByTestId("compare-a")).toBeNull();
    expect(screen.getByText(/Click a tip to start a comparison/)).toBeTruthy();
  });

  it("picks with the keyboard and labels tips for screen readers", async () => {
    const { client } = setup("learnanywhere");
    const t = tipOf("ci-pipeline");
    expect(t.getAttribute("tabindex")).toBe("0");
    const ahead = la.items.find((i) => i.branch === "ci-pipeline")!.verdict
      .ahead;
    expect(t.getAttribute("aria-label")).toBe(
      `branch ci-pipeline, Keep, 2 MB, ${ahead} commits not in main`,
    );
    expect(
      tipOf("worktree-agent-a28bf7deaa09fe8a8").getAttribute("aria-label"),
    ).toBe(
      "branch worktree-agent-a28bf7deaa09fe8a8, Safe, 485 MB, kept by ci-pipeline",
    );
    fireEvent.keyDown(t, { key: "Enter" });
    fireEvent.keyDown(tipOf("ios-port"), { key: " " });
    await flush();
    expect(client.footprintCompareCalls).toHaveLength(1);
  });

  it("shows a compare error with retry", async () => {
    const client = new FakeRouterClient();
    let fail = true;
    client.compareOutcome = async (_r, a, b) => {
      if (fail) throw new Error("boom");
      return { a, b, only_a: 1, only_b: 2, shared: 0 };
    };
    render(
      <HistoryView
        footprint={fp}
        client={client}
        initialOpen="learnanywhere"
      />,
    );
    fireEvent.click(tipOf("ci-pipeline"));
    fireEvent.click(tipOf("ios-port"));
    await flush();
    expect(screen.getByRole("alert").textContent).toContain("boom");
    fail = false;
    fireEvent.click(screen.getByText("Retry"));
    await flush();
    expect(screen.getByTestId("compare-counts").textContent).toContain(
      "2 only in B",
    );
    expect(screen.getByText(/no shared history/)).toBeTruthy();
  });

  it("toggles the axis between Sequence (default) and Time", () => {
    setup("learnanywhere");
    const seq = screen.getByRole("button", { name: "Sequence" });
    const time = screen.getByRole("button", { name: "Time" });
    expect(seq.getAttribute("aria-pressed")).toBe("true");
    const before = tipOf("ci-pipeline")
      .querySelector("circle")!
      .getAttribute("cx");
    fireEvent.click(time);
    expect(time.getAttribute("aria-pressed")).toBe("true");
    expect(
      tipOf("ci-pipeline").querySelector("circle")!.getAttribute("cx"),
    ).not.toBe(before);
  });

  it("shows the hover card with a compare hint", () => {
    setup("learnanywhere");
    fireEvent.mouseMove(tipOf("ci-pipeline"), { clientX: 10, clientY: 10 });
    expect(screen.getByTestId("footprint-hover-card").textContent).toContain(
      "click to compare",
    );
    fireEvent.click(tipOf("ci-pipeline"));
    fireEvent.mouseMove(tipOf("ios-port"), { clientX: 10, clientY: 10 });
    expect(screen.getByTestId("footprint-hover-card").textContent).toContain(
      "click to pick B",
    );
    fireEvent.mouseLeave(tipOf("ios-port"));
    expect(screen.queryByTestId("footprint-hover-card")).toBeNull();
  });
});
