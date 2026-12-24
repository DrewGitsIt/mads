import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { SessionDock, type SessionDockProps } from "./SessionDock";
import { fixtureSessions } from "../../router/fixtures";
import { resetProviderModelCache } from "../../router/useProviderModels";
import { resetProviderInfoCache } from "../../router/useProviderInfos";
import type { Model, ProviderSupport, Session } from "../../router/types";

const SONNET: Model = {
  id: "claude-sonnet-5",
  name: "Claude Sonnet 5",
  efforts: [
    { id: "low" },
    { id: "high", description: "Thinks longer" },
    { id: "xhigh" },
  ],
  default_effort: "medium",
};

function stub(models: Model[], effort?: ProviderSupport) {
  const fetchMock = vi.fn().mockImplementation((input: URL) => {
    const url = input.toString();
    if (url.endsWith("/providers")) {
      const matrix = effort ? { effort } : {};
      return Promise.resolve(new Response(JSON.stringify([{ name: "claudecode", matrix }]), { status: 200 }));
    }
    return Promise.resolve(new Response(JSON.stringify({ models }), { status: 200 }));
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

function renderDock(session: Partial<Session> = {}, props: Partial<SessionDockProps> = {}) {
  return render(
    <SessionDock
      session={{ ...fixtureSessions["session-active"], ...session }}
      mode="chat"
      onModeChange={vi.fn()}
      onChangeEffort={vi.fn()}
      {...props}
    />,
  );
}

const segment = () => document.querySelector('[data-segment="effort"]');

describe("dock effort segment", () => {
  beforeEach(() => {
    resetProviderModelCache();
    resetProviderInfoCache();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("shows the session's level by its native name", async () => {
    stub([SONNET], "native");
    renderDock({ effort: "xhigh" });
    const seg = await screen.findByRole("button", { name: "Effort: xhigh" });
    expect(seg.textContent).toContain("xhigh");
  });

  it("shows the model's default, de-emphasized, when unset", async () => {
    stub([SONNET], "native");
    renderDock();
    const seg = await screen.findByRole("button", { name: "Effort: medium (default)" });
    expect(seg.getAttribute("title")).toBe("Reasoning effort: the harness default (medium)");
  });

  it("reads plain 'default' when the harness reports no default level", async () => {
    stub([{ ...SONNET, default_effort: undefined }], "native");
    renderDock();
    expect(await screen.findByRole("button", { name: "Effort: default (default)" })).toBeTruthy();
  });

  it("is hidden for a provider without effort support", async () => {
    const fetchMock = stub([SONNET], "unsupported");
    renderDock({ effort: "high" });
    await screen.findByRole("button", { name: "Claude Sonnet 5" });
    // Both the capability matrix and the catalog have answered.
    await waitFor(() =>
      expect(fetchMock.mock.calls.filter(([u]) => String(u).endsWith("/providers")).length).toBe(2),
    );
    await waitFor(() => expect(segment()).toBeNull());
  });

  it("is hidden when the model lists no levels and none is set", async () => {
    stub([{ id: "claude-sonnet-5", name: "Claude Sonnet 5" }], "native");
    renderDock();
    await screen.findByRole("button", { name: "Claude Sonnet 5" });
    expect(segment()).toBeNull();
  });

  it("picks a level, or Default to clear, via onChangeEffort", async () => {
    stub([SONNET], "native");
    const onChangeEffort = vi.fn();
    renderDock({ effort: "low" }, { onChangeEffort });
    fireEvent.click(await screen.findByRole("button", { name: "Effort: low" }));
    expect(screen.getByRole("option", { name: "low" }).getAttribute("aria-selected")).toBe("true");
    fireEvent.click(screen.getByRole("option", { name: /^high/ }));
    expect(onChangeEffort).toHaveBeenLastCalledWith("high", "high");
    fireEvent.click(await screen.findByRole("button", { name: "Effort: low" }));
    fireEvent.click(screen.getByRole("option", { name: "Default (medium)" }));
    expect(onChangeEffort).toHaveBeenLastCalledWith("", "default (medium)");
  });

  it("is a static segment without a handler", async () => {
    stub([SONNET], "native");
    renderDock({ effort: "high" }, { onChangeEffort: undefined });
    await waitFor(() => expect(segment()?.tagName).toBe("SPAN"));
    expect(segment()?.getAttribute("aria-label")).toBe("Effort: high");
  });

  it("updates live when the session record changes", async () => {
    stub([SONNET], "native");
    const { rerender } = renderDock({ effort: "low" });
    await screen.findByRole("button", { name: "Effort: low" });
    rerender(
      <SessionDock
        session={{ ...fixtureSessions["session-active"], effort: "xhigh" }}
        mode="chat"
        onModeChange={vi.fn()}
        onChangeEffort={vi.fn()}
      />,
    );
    expect(await screen.findByRole("button", { name: "Effort: xhigh" })).toBeTruthy();
  });
});
