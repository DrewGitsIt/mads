import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type {
  FootprintCheck,
  FootprintItem,
  FootprintSafety,
} from "../../router/types";
import { EvidenceDots } from "./EvidenceDots";
import { SAFETY_COLOR } from "./safety";

function item(
  safety: FootprintSafety,
  checks: FootprintCheck[],
): FootprintItem {
  return {
    id: "r#b",
    branch: "b",
    tip: "t",
    tip_at: "2026-11-01T00:00:00Z",
    moved_at: "2026-11-01T00:00:00Z",
    subject: "s",
    owner: { kind: "unknown" },
    verdict: { kind: "kept", checks, ahead: 1, kept_by: "ios-port" },
    safety,
    history: { host: "", fork_at: "2026-11-01T00:00:00Z" },
  };
}

function dots() {
  return [...screen.getByTestId("evidence-dots").querySelectorAll("i")];
}

describe("EvidenceDots", () => {
  it("draws six dots in contract order whatever order the checks come in; missing checks read n/a", () => {
    render(
      <EvidenceDots
        item={item("safe", [
          { id: "contained", status: "pass" },
          { id: "ancestor", status: "fail" },
          { id: "patch_id", status: "fail", detail: "2 commits unmatched" },
        ])}
      />,
    );
    const d = dots();
    expect(d.map((e) => e.dataset.check)).toEqual([
      "ancestor",
      "landed",
      "patch_id",
      "squash",
      "merge_tree",
      "contained",
    ]);
    expect(d.map((e) => e.dataset.status)).toEqual([
      "fail",
      "na",
      "fail",
      "na",
      "na",
      "pass",
    ]);
    expect(d[5].style.background).toBeTruthy();
    expect(d[5].dataset.tone).toBe("safe");
  });

  it("a pass on 'kept by a branch' for a look-first item is in the review color", () => {
    render(
      <EvidenceDots
        item={item("review", [{ id: "contained", status: "pass" }])}
      />,
    );
    const last = dots()[5];
    expect(last.dataset.tone).toBe("review");
    expect(last.getAttribute("style")?.toLowerCase()).toMatch(
      new RegExp(
        `${SAFETY_COLOR.review}|${hexToRgb(SAFETY_COLOR.review).replace(/[()]/g, "\\$&")}`,
      ),
    );
  });

  it("names every check, its status and detail for assistive tech", () => {
    render(
      <EvidenceDots
        item={item("safe", [
          { id: "landed", status: "na", detail: "no Land recorded" },
          { id: "ancestor", status: "pass" },
        ])}
      />,
    );
    const label = screen.getByRole("img").getAttribute("aria-label")!;
    expect(label).toContain("In main by history: passed");
    expect(label).toContain(
      "Landed by mads: not applicable (no Land recorded)",
    );
    expect(label).toContain("Squashed into main: not applicable");
    expect(label).toContain("Kept by a branch: not applicable");
  });
});

function hexToRgb(hex: string): string {
  const n = parseInt(hex.slice(1), 16);
  return `rgb(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255})`;
}
