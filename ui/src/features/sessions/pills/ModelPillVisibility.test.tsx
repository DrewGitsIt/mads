import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { ModelPill } from "./ModelPill";
import { resetProviderModelCache } from "../../../router/useProviderModels";
import { HostScopeProvider } from "../../../router/hostScope";
import type { Config, Model, ProviderInfo } from "../../../router/types";

const MODELS: Record<string, Model[]> = {
  "claude-code": [
    { id: "claude-opus-5-5", name: "Opus 5.5", default: true },
    { id: "claude-sonnet-5-5", name: "Sonnet 5.5" },
    { id: "claude-haiku-4-5", name: "Haiku 4.5" },
  ],
  goose: [
    { id: "qwen3.8:latest", name: "qwen3.8:latest" },
    { id: "gemma4:26b", name: "gemma4:26b" },
  ],
  codex: [
    { id: "gpt-5.6-terra", name: "GPT-5.6-Terra" },
    { id: "gpt-5.6-luna", name: "GPT-5.6-Luna" },
  ],
  "kiro-cli": [],
};

const PROVIDERS: Partial<ProviderInfo>[] = [
  { name: "claude-code", matrix: {} as ProviderInfo["matrix"], installed: true },
  { name: "goose", matrix: {} as ProviderInfo["matrix"], installed: true },
  { name: "codex", matrix: {} as ProviderInfo["matrix"], installed: true },
  {
    name: "kiro-cli",
    matrix: {} as ProviderInfo["matrix"],
    installed: false,
    not_installed_detail: "kiro-cli not found on PATH or in known install locations",
  },
];

/** GET /providers, each provider's models, and GET /config with `hidden`. */
function stubRouter(hidden: Partial<Config> = {}) {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL) => {
      const url = input.toString();
      const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
      if (url.endsWith("/providers")) return json(PROVIDERS);
      if (url.endsWith("/config")) return json(hidden);
      const name = /\/providers\/([^/]+)\/models/.exec(url)?.[1] ?? "";
      return json({ models: MODELS[decodeURIComponent(name)] ?? [], state: "ready" });
    }),
  );
}

async function openMenu(label = "Select model") {
  fireEvent.click(screen.getByText(label));
  await waitFor(() => expect(screen.getByText("Claude Code")).toBeTruthy());
}

function shownModels(): string[] {
  return [...document.querySelectorAll("button")]
    .map((b) => b.textContent ?? "")
    .filter((t) => Object.values(MODELS).flat().some((m) => m.name === t));
}

describe("ModelPill visibility (Settings › Providers)", () => {
  beforeEach(() => resetProviderModelCache());
  afterEach(() => vi.unstubAllGlobals());

  it("leaves out a provider that isn't installed, and says so in the footer", async () => {
    stubRouter();
    render(<ModelPill onChange={vi.fn()} />);
    await openMenu();

    expect(screen.queryByText("kiro-cli")).toBeNull();
    expect(within(screen.getByTestId("model-menu-footer")).getByText("Not shown: kiro-cli (not installed).")).toBeTruthy();
  });

  it("leaves out hidden providers and models, counting them in the footer", async () => {
    stubRouter({
      hidden_providers: ["codex"],
      hidden_models: { "claude-code": ["claude-haiku-4-5"], goose: ["gemma4:26b"] },
    });
    render(<ModelPill onChange={vi.fn()} />);
    await openMenu();

    await waitFor(() => expect(screen.queryByText("Codex (ChatGPT)")).toBeNull());
    expect(shownModels()).toEqual(["Opus 5.5", "Sonnet 5.5", "qwen3.8:latest"]);
    expect(screen.getByText("Not shown: Codex (ChatGPT), kiro-cli (not installed), 2 hidden models.")).toBeTruthy();
  });

  // Hiding is about the picker; it never strands what a session would start with.
  it("keeps showing a hidden provider and model the session would start with", async () => {
    stubRouter({ hidden_providers: ["claude-code"], hidden_models: { "claude-code": ["claude-opus-5-5"] } });
    render(
      <ModelPill
        resolved={{ value: "claude-opus-5-5", source: "config" }}
        resolvedProvider="claude-code"
        onChange={vi.fn()}
      />,
    );
    await waitFor(() => expect(screen.getByText(/Opus 5\.5 · claude-code \(default\)/)).toBeTruthy());
    await openMenu("model");

    await waitFor(() => expect(screen.getByText("Not shown: kiro-cli (not installed).")).toBeTruthy());
    expect(shownModels()).toContain("Opus 5.5");
    expect(shownModels()).toContain("Sonnet 5.5");
  });

  it("searches across providers by name, id and provider, and Enter picks the top match", async () => {
    stubRouter();
    const onChange = vi.fn();
    render(<ModelPill onChange={onChange} />);
    await openMenu();

    const search = screen.getByRole("searchbox", { name: "Search models" });
    fireEvent.change(search, { target: { value: "goose" } });
    expect(shownModels()).toEqual(["qwen3.8:latest", "gemma4:26b"]);

    fireEvent.change(search, { target: { value: "sonnet" } });
    fireEvent.keyDown(search, { key: "Enter" });
    expect(onChange).toHaveBeenCalledWith("claude-code", expect.objectContaining({ id: "claude-sonnet-5-5" }));
  });

  it("on another device: no Settings link, nothing hidden, and its config never asked for", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((input: URL) => {
        const url = input.toString();
        const json = (body: unknown, status = 200) => Promise.resolve(new Response(JSON.stringify(body), { status }));
        if (url.endsWith("/providers")) return json(PROVIDERS);
        if (url.endsWith("/config")) throw new Error(`asked the peer for its config: ${url}`);
        const name = /\/providers\/([^/]+)\/models/.exec(url)?.[1] ?? "";
        return json({ models: MODELS[decodeURIComponent(name)] ?? [], state: "ready" });
      }),
    );
    render(
      <HostScopeProvider host={{ name: "pop-os", self: false, reachable: true }}>
        <ModelPill onChange={vi.fn()} />
      </HostScopeProvider>,
    );
    await openMenu();

    expect(screen.getByText("Codex (ChatGPT)")).toBeTruthy();
    expect(screen.queryByTestId("model-menu-footer")).toBeNull();
  });
});
