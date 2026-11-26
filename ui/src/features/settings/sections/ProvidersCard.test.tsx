import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { ProvidersCard } from "./ProvidersCard";
import { resetProviderModelCache } from "../../../router/useProviderModels";
import type { Config, Model, Workspace } from "../../../router/types";
import { fixtureConfig } from "../../../router/fixtures";

const MODELS: Record<string, { models: Model[]; state: string; detail?: string }> = {
  "claude-code": {
    state: "ready",
    models: [
      { id: "claude-opus-5-5", name: "Opus 5.5" },
      { id: "claude-sonnet-5-5", name: "Sonnet 5.5" },
    ],
  },
  goose: {
    state: "ready",
    models: Array.from({ length: 16 }, (_, i) => ({ id: `model-${i}:latest`, name: `model-${i}:latest` })),
  },
  hermes: { state: "unavailable", models: [], detail: "session/new: Internal error" },
  "kiro-cli": { state: "unavailable", models: [] },
};

const WORKSPACES: Partial<Workspace>[] = [
  { id: "ws1", name: "mads", defaults: { provider: "goose", model: "model-3:latest" } },
];

beforeEach(() => {
  resetProviderModelCache();
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL) => {
      const url = input.toString();
      const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
      if (url.endsWith("/providers")) {
        return json([
          { name: "claude-code", matrix: {}, installed: true },
          { name: "goose", matrix: {}, installed: true },
          { name: "hermes", matrix: {}, installed: true },
          { name: "kiro-cli", matrix: {}, installed: false, not_installed_detail: "kiro-cli not found on PATH" },
        ]);
      }
      if (url.endsWith("/workspaces")) return json(WORKSPACES);
      const name = decodeURIComponent(/\/providers\/([^/]+)\/models/.exec(url)?.[1] ?? "");
      return json(MODELS[name]);
    }),
  );
});

afterEach(() => vi.unstubAllGlobals());

/** The card over a live draft, so toggles compose; `onDraft` sees each one. */
function Harness({ initial, onDraft }: { initial: Partial<Config>; onDraft: (c: Config) => void }) {
  const [draft, setDraft] = useState<Config>({ ...fixtureConfig, ...initial });
  return (
    <ProvidersCard
      draft={draft}
      setDraft={(next) => {
        setDraft(next);
        onDraft(next);
      }}
    />
  );
}

const row = (name: string) => document.querySelector(`[data-provider="${name}"]`) as HTMLElement;
const findRow = (name: string) =>
  waitFor(() => {
    expect(row(name)).toBeTruthy();
    return row(name);
  });

describe("ProvidersCard", () => {
  it("lists every provider with its status, the harness's own error, and the not-installed reason", async () => {
    render(<Harness initial={{}} onDraft={vi.fn()} />);
    await waitFor(() => expect(row("kiro-cli")).toBeTruthy());

    expect(within(row("claude-code")).getByText("ready")).toBeTruthy();
    expect(within(row("hermes")).getByText("can't list models")).toBeTruthy();
    expect(within(row("hermes")).getByText("session/new: Internal error")).toBeTruthy();
    expect(within(row("kiro-cli")).getByText("not installed")).toBeTruthy();
    expect(within(row("kiro-cli")).getByText("kiro-cli not found on PATH")).toBeTruthy();
    // Nothing to toggle for a provider that isn't there.
    expect(within(row("kiro-cli")).queryByRole("switch")).toBeNull();
  });

  it("a provider's switch adds it to and removes it from hidden_providers", async () => {
    const onDraft = vi.fn();
    render(<Harness initial={{ hidden_providers: ["hermes"] }} onDraft={onDraft} />);
    const goose = await screen.findByRole("switch", { name: "Show goose in the model picker" });
    expect(goose.getAttribute("aria-checked")).toBe("true");

    fireEvent.click(goose);
    expect(onDraft).toHaveBeenLastCalledWith(expect.objectContaining({ hidden_providers: ["hermes", "goose"] }));
    fireEvent.click(screen.getByRole("switch", { name: "Show Hermes in the model picker" }));
    expect(onDraft).toHaveBeenLastCalledWith(expect.objectContaining({ hidden_providers: ["goose"] }));
  });

  it("the model count opens chips that hide and show models, keyed by provider", async () => {
    const onDraft = vi.fn();
    render(<Harness initial={{}} onDraft={onDraft} />);
    fireEvent.click(await within(await findRow("claude-code")).findByRole("button", { name: /2 models/ }));

    const chips = screen.getByTestId("provider-models-claude-code");
    fireEvent.click(within(chips).getByRole("button", { name: "Sonnet 5.5" }));
    expect(onDraft).toHaveBeenLastCalledWith(
      expect.objectContaining({ hidden_models: { "claude-code": ["claude-sonnet-5-5"] } }),
    );
    expect(within(row("claude-code")).getByRole("button", { name: /1 of 2 models/ })).toBeTruthy();
    expect(within(chips).getByRole("button", { name: "Sonnet 5.5" }).getAttribute("aria-pressed")).toBe("false");

    // Show all clears the provider's entry rather than leaving an empty list.
    fireEvent.click(within(chips).getByRole("button", { name: "Show all" }));
    expect(onDraft).toHaveBeenLastCalledWith(expect.objectContaining({ hidden_models: {} }));
  });

  it("past 15 models the chips get a filter", async () => {
    render(<Harness initial={{}} onDraft={vi.fn()} />);
    fireEvent.click(await within(await findRow("goose")).findByRole("button", { name: /16 models/ }));
    const chips = screen.getByTestId("provider-models-goose");
    fireEvent.change(within(chips).getByRole("searchbox", { name: "Filter goose models" }), { target: { value: "model-1" } });
    expect(within(chips).getAllByRole("button", { pressed: true }).map((b) => b.textContent)).toEqual([
      "model-1:latest",
      "model-10:latest",
      "model-11:latest",
      "model-12:latest",
      "model-13:latest",
      "model-14:latest",
      "model-15:latest",
    ]);
  });

  it("marks what a default uses, and says hiding it keeps the default working", async () => {
    render(<Harness initial={{ default_provider: "claude-code", default_model: "claude-opus-5-5" }} onDraft={vi.fn()} />);
    fireEvent.click(await within(await findRow("claude-code")).findByRole("button", { name: /2 models/ }));
    const opus = within(screen.getByTestId("provider-models-claude-code")).getByRole("button", { name: /Opus 5\.5/ });
    expect(opus.title).toMatch(/Used as the default by your default model\. Hiding it keeps those working/);

    // A workspace's default counts too.
    fireEvent.click(within(row("goose")).getByRole("button", { name: /16 models/ }));
    const m3 = within(screen.getByTestId("provider-models-goose")).getByRole("button", { name: /model-3:latest/ });
    expect(m3.title).toMatch(/workspace mads/);
  });
});
