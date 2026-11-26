import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ModelPill } from "./ModelPill";
import { resetProviderModelCache } from "../../../router/useProviderModels";

/** Scripts GET /providers plus one provider's models response. */
function stubCatalog(body: unknown) {
  vi.stubGlobal(
    "fetch",
    vi.fn().mockImplementation((input: URL) => {
      const url = input.toString();
      if (url.endsWith("/providers")) {
        return Promise.resolve(
          new Response(JSON.stringify([{ name: "claude-code", matrix: {} }]), { status: 200 }),
        );
      }
      return Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
    }),
  );
}

// An empty model list means three different things, and the menu used to
// collapse all of them into a blank group under the provider name — the
// user could not tell a missing binary from a provider that genuinely
// offers nothing.
describe("ModelPill empty states", () => {
  beforeEach(() => {
    resetProviderModelCache();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  // The harness's own error is Settings' to show in full; the menu says
  // what's wrong in a word and links there.
  it("says an unavailable catalog can't list models and links to Settings", async () => {
    stubCatalog({ models: [], state: "unavailable", detail: "claude model discovery: not logged in" });
    const opened = vi.fn();
    window.addEventListener("mads:open-settings", opened);

    render(<ModelPill onChange={vi.fn()} />);
    fireEvent.click(screen.getByText("Select model"));

    await waitFor(() => expect(screen.getByText(/can't list models/)).toBeTruthy());
    expect(screen.queryByText(/not logged in/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Settings ›" }));
    expect(opened).toHaveBeenCalledTimes(1);
    expect(window.location.hash).toBe("#models");
    window.removeEventListener("mads:open-settings", opened);
  });

  it("says it is still discovering rather than showing an empty menu", async () => {
    stubCatalog({ models: [], state: "refreshing" });

    render(<ModelPill onChange={vi.fn()} />);
    fireEvent.click(screen.getByText("Select model"));

    await waitFor(() => expect(screen.getByText("discovering models…")).toBeTruthy());
  });

  it("reports a genuinely empty catalog as no models", async () => {
    stubCatalog({ models: [], state: "ready" });

    render(<ModelPill onChange={vi.fn()} />);
    fireEvent.click(screen.getByText("Select model"));

    await waitFor(() => expect(screen.getByText("no models")).toBeTruthy());
  });
});
