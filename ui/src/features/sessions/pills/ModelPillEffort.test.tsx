import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { ModelPill } from "./ModelPill";
import { resetProviderModelCache } from "../../../router/useProviderModels";
import { resetProviderInfoCache } from "../../../router/useProviderInfos";
import type { Model, ProviderInfo } from "../../../router/types";

const LEVELS = [{ id: "low" }, { id: "medium" }, { id: "high" }, { id: "xhigh", description: "Extra high" }, { id: "max" }];

const MODELS: Record<string, Model[]> = {
  "claude-code": [
    { id: "claude-opus-5-5", name: "Opus 5.5", default: true, efforts: LEVELS, default_effort: "medium" },
    {
      id: "claude-sonnet-4-6",
      name: "Sonnet 4.6",
      efforts: [{ id: "low" }, { id: "medium" }, { id: "high" }],
      default_effort: "medium",
    },
    { id: "claude-haiku-4-5", name: "Haiku 4.5" },
  ],
  codex: [
    { id: "gpt-5.6-luna", name: "GPT-5.6-Luna", efforts: [{ id: "low" }, { id: "high" }] },
    { id: "gpt-5.6-terra", name: "GPT-5.6-Terra", efforts: [{ id: "low" }, { id: "high" }] },
    { id: "gpt-5.6-sol", name: "GPT-5.6-Sol", efforts: [{ id: "low" }, { id: "high" }] },
  ],
  hermes: [{ id: "hermes-default", name: "Default model", efforts: [{ id: "high" }] }],
};

const PROVIDERS: Partial<ProviderInfo>[] = [
  { name: "claude-code", matrix: { effort: "native" } as unknown as ProviderInfo["matrix"], installed: true },
  { name: "codex", matrix: { effort: "native" } as unknown as ProviderInfo["matrix"], installed: true },
  // A harness that can't: its model's levels never show.
  { name: "hermes", matrix: { effort: "unsupported" } as unknown as ProviderInfo["matrix"], installed: true },
];

/** Seven models: past SEARCH_THRESHOLD, so the menu has its search field. */
function stubRouter(models: Record<string, Model[]> = MODELS) {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL) => {
      const url = input.toString();
      const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
      if (url.endsWith("/providers")) return json(PROVIDERS);
      if (url.endsWith("/config")) return json({});
      const name = /\/providers\/([^/]+)\/models/.exec(url)?.[1] ?? "";
      return json({ models: models[decodeURIComponent(name)] ?? [], state: "ready" });
    }),
  );
}

/** A Launchpad-like owner of the staged model + effort. */
function Harness({
  initial,
  onEffort = () => {},
}: {
  initial: { provider: string; model: string; effort?: string };
  onEffort?: (e: string | undefined) => void;
}) {
  const [s, setS] = useState(initial);
  return (
    <ModelPill
      provider={s.provider}
      model={s.model}
      effort={s.effort}
      onChange={(provider, m) => setS((prev) => ({ ...prev, provider, model: m.id }))}
      onEffortChange={(effort) => {
        onEffort(effort);
        setS((prev) => ({ ...prev, effort }));
      }}
    />
  );
}

const trigger = () => screen.getAllByRole("button").find((b) => b.textContent?.startsWith("model"))!;

async function settled(text: RegExp) {
  await waitFor(() => expect(trigger().textContent).toMatch(text));
}

async function open() {
  fireEvent.click(trigger());
  await waitFor(() => expect(screen.getByText("Claude Code")).toBeTruthy());
}

describe("ModelPill effort pane", () => {
  beforeEach(() => {
    resetProviderModelCache();
    resetProviderInfoCache();
    stubRouter();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("shows the selected model's levels with a Default row, the current one checked", async () => {
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5", effort: "high" }} />);
    await settled(/Opus 5\.5 · claude-code · high/);
    await open();

    const pane = screen.getByRole("radiogroup", { name: "Effort · Opus 5.5" });
    const rows = [...pane.querySelectorAll('[role="radio"]')];
    expect(rows.map((r) => r.querySelector("span:nth-child(2)")?.textContent)).toEqual([
      "Default (medium)",
      "low",
      "medium",
      "high",
      "xhigh",
      "max",
    ]);
    expect(screen.getByRole("radio", { name: /^high/ }).getAttribute("aria-checked")).toBe("true");
    // The harness's description is the secondary line.
    expect(screen.getByRole("radio", { name: /xhigh/ }).textContent).toContain("Extra high");
  });

  it("has no pane when the model lists no levels", async () => {
    render(<Harness initial={{ provider: "claude-code", model: "claude-haiku-4-5" }} />);
    await settled(/Haiku 4\.5 · claude-code$/);
    await open();
    expect(screen.queryByRole("radiogroup")).toBeNull();
  });

  it("has no pane when the provider can't do effort, whatever its models list", async () => {
    render(<Harness initial={{ provider: "hermes", model: "hermes-default" }} />);
    await settled(/Default model · hermes$/);
    await open();
    expect(screen.queryByRole("radiogroup")).toBeNull();
  });

  it("reads model · level when set, the default dimmed when unset, and nothing when unsupported", async () => {
    const { unmount } = render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5", effort: "max" }} />);
    await settled(/· max$/);
    expect(screen.getByTestId("model-pill-effort").className).not.toMatch(/effortUnset/);
    unmount();

    const second = render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5" }} />);
    await settled(/Opus 5\.5 · claude-code · medium$/);
    expect(screen.getByTestId("model-pill-effort").className).toMatch(/effortUnset/);
    second.unmount();

    // No default_effort reported: "default", still dimmed.
    render(<Harness initial={{ provider: "codex", model: "gpt-5.6-luna" }} />);
    await settled(/GPT-5\.6-Luna · codex · default$/);
  });

  it("picking a level stages it, keeps the model and closes the menu", async () => {
    const onEffort = vi.fn();
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5" }} onEffort={onEffort} />);
    await settled(/· medium$/);
    await open();
    fireEvent.click(screen.getByRole("radio", { name: /^xhigh/ }));

    expect(onEffort).toHaveBeenLastCalledWith("xhigh");
    expect(screen.queryByRole("radiogroup")).toBeNull();
    await settled(/Opus 5\.5 · claude-code · xhigh$/);

    // Default clears it again.
    await open();
    fireEvent.click(screen.getByRole("radio", { name: /Default \(medium\)/ }));
    expect(onEffort).toHaveBeenLastCalledWith(undefined);
    await settled(/Opus 5\.5 · claude-code · medium$/);
  });

  it("a model change clears a level the new model doesn't take and keeps one it does", async () => {
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5", effort: "high" }} />);
    await settled(/· high$/);

    await open();
    fireEvent.click(screen.getByText("Sonnet 4.6"));
    await settled(/Sonnet 4\.6 · claude-code · high$/);

    await open();
    fireEvent.click(screen.getByRole("radio", { name: /^low/ }));
    await settled(/· low$/);
    await open();
    fireEvent.click(screen.getByText("Opus 5.5"));
    await settled(/Opus 5\.5 · claude-code · low$/);

    await open();
    fireEvent.click(screen.getByRole("radio", { name: /^xhigh/ }));
    await open();
    fireEvent.click(screen.getByText("Sonnet 4.6"));
    await settled(/Sonnet 4\.6 · claude-code · medium$/);
    expect(screen.getByTestId("model-pill-effort").className).toMatch(/effortUnset/);
  });

  it("clears a level when the pick moves to a model with no levels", async () => {
    const onEffort = vi.fn();
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5", effort: "max" }} onEffort={onEffort} />);
    await settled(/· max$/);
    await open();
    fireEvent.click(screen.getByText("Haiku 4.5"));
    await settled(/Haiku 4\.5 · claude-code$/);
    expect(onEffort).toHaveBeenCalledWith(undefined);
  });

  it("the pane is reachable by keyboard: → from search, ↑/↓ inside, ← back", async () => {
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5", effort: "high" }} />);
    await settled(/· high$/);
    await open();

    const search = screen.getByRole("searchbox", { name: "Search models" });
    act(() => search.focus());
    fireEvent.keyDown(search, { key: "ArrowRight" });
    const high = screen.getByRole("radio", { name: /^high/ });
    expect(document.activeElement).toBe(high);

    fireEvent.keyDown(high, { key: "ArrowDown" });
    expect(document.activeElement).toBe(screen.getByRole("radio", { name: /^xhigh/ }));
    fireEvent.keyDown(document.activeElement!, { key: "ArrowUp" });
    fireEvent.keyDown(document.activeElement!, { key: "ArrowUp" });
    expect(document.activeElement).toBe(screen.getByRole("radio", { name: /^medium/ }));

    fireEvent.keyDown(document.activeElement!, { key: "ArrowLeft" });
    expect(document.activeElement).toBe(search);

    // The list's own keys still work: search + Enter picks a model.
    fireEvent.change(search, { target: { value: "sonnet" } });
    fireEvent.keyDown(search, { key: "Enter" });
    await settled(/Sonnet 4\.6 · claude-code · high$/);
  });

  it("→ in the search field only leaves it with the caret at the end", async () => {
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5" }} />);
    await settled(/· medium$/);
    await open();
    const search = screen.getByRole("searchbox", { name: "Search models" }) as HTMLInputElement;
    fireEvent.change(search, { target: { value: "opus" } });
    act(() => {
      search.focus();
      search.setSelectionRange(1, 1);
    });
    fireEvent.keyDown(search, { key: "ArrowRight" });
    expect(document.activeElement).toBe(search);

    act(() => search.setSelectionRange(4, 4));
    fireEvent.keyDown(search, { key: "ArrowRight" });
    // Unset: the Default row is the checked one.
    expect(document.activeElement).toBe(screen.getByRole("radio", { name: /Default \(medium\)/ }));
  });

  it("without onEffortChange there is no pane and no effort text", async () => {
    render(<ModelPill provider="claude-code" model="claude-opus-5-5" onChange={vi.fn()} />);
    await waitFor(() => expect(trigger().textContent).toMatch(/Opus 5\.5 · claude-code$/));
    await open();
    expect(screen.queryByRole("radiogroup")).toBeNull();
    expect(screen.queryByTestId("model-pill-effort")).toBeNull();
  });

  it("a short menu (no search field): → from a model row reaches the pane, ← returns to the selected row", async () => {
    stubRouter({ "claude-code": MODELS["claude-code"] });
    render(<Harness initial={{ provider: "claude-code", model: "claude-opus-5-5" }} />);
    await settled(/· medium$/);
    await open();
    expect(screen.queryByRole("searchbox")).toBeNull();

    const opus = screen.getByText("Opus 5.5").closest("button")!;
    act(() => opus.focus());
    fireEvent.keyDown(opus, { key: "ArrowRight" });
    expect(document.activeElement).toBe(screen.getByRole("radio", { name: /Default \(medium\)/ }));
    fireEvent.keyDown(document.activeElement!, { key: "ArrowLeft" });
    expect(document.activeElement).toBe(opus);
  });

  it("an unstaged pill whose resolved model moves to one without the level clears it", async () => {
    const onEffortChange = vi.fn();
    const props = { resolvedProvider: "claude-code", effort: "xhigh", onChange: vi.fn(), onEffortChange };
    const { rerender } = render(<ModelPill {...props} resolved={{ value: "claude-opus-5-5", source: "config" }} />);
    await waitFor(() => expect(trigger().textContent).toMatch(/Opus 5\.5 · claude-code \(default\) · xhigh$/));
    expect(onEffortChange).not.toHaveBeenCalled();

    rerender(<ModelPill {...props} resolved={{ value: "claude-sonnet-4-6", source: "workspace" }} />);
    await waitFor(() => expect(onEffortChange).toHaveBeenCalledWith(undefined));
  });
});
