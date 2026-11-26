import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { Popover } from "../../../components/Popover/Popover";
import { PillMenu, SEARCH_THRESHOLD, type PillMenuItem } from "./PillMenu";

function items(names: string[], onPick = vi.fn()): PillMenuItem[] {
  return names.map((name) => ({ key: name, label: name, onPick: () => onPick(name) }));
}

const SEVEN = ["Opus 5.5", "Sonnet 5.5", "Sonnet 5", "Haiku 4.5", "GPT-5.6-Terra", "GPT-5.6-Luna", "qwen3.8"];

describe("PillMenu", () => {
  it("has no search field at or under the threshold", () => {
    render(<PillMenu placeholder="Search models" items={items(SEVEN.slice(0, SEARCH_THRESHOLD))} />);
    expect(screen.queryByRole("searchbox")).toBeNull();
  });

  it("past the threshold, focuses a search field that narrows by label, description and keywords", () => {
    render(
      <PillMenu
        placeholder="Search models"
        items={[
          ...items(SEVEN),
          { key: "rev", label: "code-reviewer", description: "Pipeline stage: review", onPick: vi.fn() },
          { key: "id", label: "Fable 5.1", keywords: ["claude-fable-5-1"], onPick: vi.fn() },
        ]}
      />,
    );
    const search = screen.getByRole("searchbox", { name: "Search models" });
    expect(document.activeElement).toBe(search);

    fireEvent.change(search, { target: { value: "son" } });
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual(["Sonnet 5.5", "Sonnet 5"]);

    fireEvent.change(search, { target: { value: "stage" } });
    expect(screen.getByRole("button", { name: /code-reviewer/ })).toBeTruthy();

    fireEvent.change(search, { target: { value: "claude-fable" } });
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual(["Fable 5.1"]);
  });

  it("marks the matched run in each label", () => {
    render(<PillMenu placeholder="Search models" items={items(SEVEN)} />);
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "SON" } });
    const marks = document.querySelectorAll("mark");
    expect([...marks].map((m) => m.textContent)).toEqual(["Son", "Son"]);
  });

  it("Enter picks the top match; ↑/↓ move the highlight first, wrapping", () => {
    const onPick = vi.fn();
    render(<PillMenu placeholder="Search models" items={items(SEVEN, onPick)} />);
    const search = screen.getByRole("searchbox");

    fireEvent.change(search, { target: { value: "gpt" } });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onPick).toHaveBeenLastCalledWith("GPT-5.6-Terra");

    fireEvent.keyDown(search, { key: "ArrowDown" });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onPick).toHaveBeenLastCalledWith("GPT-5.6-Luna");

    fireEvent.keyDown(search, { key: "ArrowDown" });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onPick).toHaveBeenLastCalledWith("GPT-5.6-Terra");

    fireEvent.keyDown(search, { key: "ArrowUp" });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onPick).toHaveBeenLastCalledWith("GPT-5.6-Luna");
  });

  it("Escape clears a search without closing the menu; the next Escape closes it", () => {
    const onClose = vi.fn();
    render(
      <Popover open onClose={onClose} anchor={<button type="button">model</button>}>
        <PillMenu placeholder="Search models" items={items(SEVEN)} />
      </Popover>,
    );
    const search = screen.getByRole("searchbox");
    fireEvent.change(search, { target: { value: "gpt" } });

    fireEvent.keyDown(search, { key: "Escape" });
    expect((search as HTMLInputElement).value).toBe("");
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.keyDown(search, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("keeps the pinned row last whatever the search, and says when nothing else matches", () => {
    render(
      <PillMenu
        placeholder="Search personas"
        items={items(SEVEN)}
        pinned={{ key: "auto", label: "Auto", onPick: vi.fn() }}
      />,
    );
    const names = () => screen.getAllByRole("button").map((b) => b.textContent);
    expect(names().at(-1)).toBe("Auto");

    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "haiku" } });
    expect(names()).toEqual(["Haiku 4.5", "Auto"]);

    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "zzz" } });
    expect(names()).toEqual(["Auto"]);
    expect(screen.getByText("No match for “zzz”")).toBeTruthy();
  });

  it("hides groups a search empties, and group notes while searching", () => {
    render(
      <PillMenu
        placeholder="Search models"
        groups={[
          { key: "claude-code", label: "Claude Code" },
          { key: "hermes", label: "Hermes", note: <div>can't list models</div> },
        ]}
        items={SEVEN.map((name) => ({ key: name, label: name, group: "claude-code", onPick: vi.fn() }))}
      />,
    );
    expect(screen.getByText("Hermes")).toBeTruthy();
    expect(screen.getByText("can't list models")).toBeTruthy();

    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "opus" } });
    expect(screen.queryByText("Hermes")).toBeNull();
    expect(screen.queryByText("can't list models")).toBeNull();
    expect(screen.getByText("Claude Code")).toBeTruthy();
  });
});
