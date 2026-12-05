import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AboutSection } from "./AboutSection";
import { fixtureConfig, fixtureUpdateStatus, fixtureVersionInfo } from "../../../router/fixtures";
import { requestNotesFocus, setUpdateStatus } from "../state/updateStore";
import { resetAppUpdateForTests } from "../../update/useAppUpdate";
import type { UseConfig } from "../state/useConfig";
import type { UpdateCheckResult, UpdateStatus } from "../../../router/types";

function makeConfig(overrides: Partial<UseConfig> = {}): UseConfig {
  return {
    saved: fixtureConfig,
    draft: fixtureConfig,
    loading: false,
    fieldErrors: {},
    dirtyFields: [],
    setDraft: vi.fn(),
    save: vi.fn().mockResolvedValue(true),
    saveFields: vi.fn().mockResolvedValue(true),
    refetch: vi.fn().mockResolvedValue(undefined),
    ...overrides,
  };
}

const devDraft = { ...fixtureConfig, feature_flags: { ...fixtureConfig.feature_flags, developer: true } };

const newer: UpdateCheckResult = {
  current_version: "0.1.0-dev",
  latest_version: "v0.5.0",
  update_available: true,
  notes: "Faster startup.",
  app_update_available: true,
  app_release_url: "https://github.com/DrewGitsIt/mads/releases/tag/v0.5.0",
};

describe("AboutSection", () => {
  beforeEach(() => setUpdateStatus(null));
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  /** Answers by route; `status` and `check` can change between calls. */
  function stubRouter(state: { check: UpdateCheckResult; status: UpdateStatus }) {
    const fetchMock = vi.fn().mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
      const key = `${init?.method ?? "GET"} ${new URL(String(input)).pathname}`;
      let body: unknown;
      switch (key) {
        case "GET /version":
          body = fixtureVersionInfo;
          break;
        case "POST /update/check":
          body = state.check;
          break;
        case "GET /update/status":
          body = state.status;
          break;
        case "POST /update/stage":
          state.status = { ...state.status, stage: { phase: "downloading", version: "v0.5.0", done: 1, total: 4 } };
          body = state.status;
          break;
        case "POST /update/apply":
          state.status = {
            ...state.status,
            pending_request: { name: "v0.5.0", mode: JSON.parse(String(init?.body)).mode, requested_at: "" },
            supervisor: {
              present: true,
              switch: { phase: "waiting_idle", to: "v0.5.0", busy: { turns: 2, pipeline_tasks: 0 }, at: "" },
            },
          };
          body = state.status;
          break;
        case "DELETE /update/apply":
          state.status = { ...state.status, pending_request: null };
          body = state.status;
          break;
        default:
          throw new Error(`unexpected fetch: ${key}`);
      }
      return Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));
    });
    vi.stubGlobal("fetch", fetchMock);
    return fetchMock;
  }

  const posts = (m: ReturnType<typeof vi.fn>, path: string) =>
    m.mock.calls.filter((c) => String(c[0]).endsWith(path) && c[1]?.method === "POST");

  it("checks once when it opens and shows the version", async () => {
    const fetchMock = stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText(/You’re on 0\.1\.0-dev/)).toBeTruthy());
    await waitFor(() => expect(screen.getByText(/on the latest release/i)).toBeTruthy());
    expect(posts(fetchMock, "/update/check")).toHaveLength(1);
  });

  it("the button checks again", async () => {
    const fetchMock = stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText(/on the latest release/i)).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: /check for updates/i }));
    await waitFor(() => expect(posts(fetchMock, "/update/check")).toHaveLength(2));
  });

  const supervised = (over: Partial<UpdateStatus> = {}): UpdateStatus => ({
    ...fixtureUpdateStatus,
    supervisor: { present: true, switch: null },
    ...over,
  });

  it("an update not downloaded yet (automatic downloads off): the one button downloads, and the update follows", async () => {
    const fetchMock = stubRouter({ check: newer, status: supervised() });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText("v0.5.0 is available")).toBeTruthy());
    expect(screen.getByTestId("release-notes").textContent).toBe("Faster startup.");
    expect(screen.queryByText(/more$/)).toBeNull(); // short notes have nothing to expand
    const page = screen.getByRole("link", { name: "What’s new in v0.5.0 →" }) as HTMLAnchorElement;
    expect(page.href).toBe("https://github.com/DrewGitsIt/mads/releases/tag/v0.5.0");
    const link = screen.getByRole("link", { name: /see the release/i }) as HTMLAnchorElement;
    expect(link.href).toBe(newer.app_release_url);
    expect(screen.queryByRole("button", { name: "Download" })).toBeNull(); // one button, not two

    fireEvent.click(screen.getByRole("button", { name: "Update to v0.5.0" }));
    await waitFor(() => expect(screen.getByTestId("update-progress").textContent).toBe("Downloading v0.5.0… 25% of 1 MB"));
    expect(posts(fetchMock, "/update/stage")).toHaveLength(1);
    expect(screen.getByLabelText("Download progress")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Update to v0.5.0" }) as HTMLButtonElement).disabled).toBe(true);
    expect(posts(fetchMock, "/update/apply")).toHaveLength(0); // not until it is downloaded
  });

  it("downloaded: one primary button; the click applies when idle, then shows the live wait with a Cancel that withdraws", async () => {
    const staged = supervised({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } });
    const fetchMock = stubRouter({ check: newer, status: staged });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText("v0.5.0 is ready to install")).toBeTruthy());
    expect(screen.getByText("Downloaded")).toBeTruthy();
    expect(screen.getAllByRole("button").filter((b) => /^Update/.test(b.textContent ?? ""))).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "Update to v0.5.0" }));
    await waitFor(() => expect(screen.getByText("Waiting for 2 sessions to finish…")).toBeTruthy());
    expect(screen.getByText("mads updates as soon as they're idle.")).toBeTruthy();
    const apply = fetchMock.mock.calls.find((c) => String(c[0]).endsWith("/update/apply") && c[1]?.method === "POST");
    expect(JSON.parse(String(apply?.[1]?.body))).toEqual({ mode: "when_idle" });
    expect(screen.queryByRole("button", { name: /Update to/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "Restart now" })).toBeNull(); // decision 29

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Update to v0.5.0" })).toBeTruthy());
  });

  it("the click prompts first (prepare-update), and a cancelled prompt aborts before anything is requested", async () => {
    const staged = supervised({ stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } });
    const fetchMock = stubRouter({ check: newer, status: staged });
    const order: string[] = [];
    const prepareUpdate = vi.fn().mockImplementation(async () => {
      order.push("prepare");
      return { ok: false, reason: "cancelled", message: "cancelled" };
    });
    window.mads = { app: { info: vi.fn().mockResolvedValue(null), installStaged: vi.fn(), relaunch: vi.fn(), prepareUpdate } } as unknown as Window["mads"];
    resetAppUpdateForTests();
    try {
      render(<AboutSection config={makeConfig()} />);
      fireEvent.click(await screen.findByRole("button", { name: "Update to v0.5.0" }));
      await waitFor(() => expect(screen.getByText("The install was cancelled; the app wasn't changed.")).toBeTruthy());
      expect(prepareUpdate).toHaveBeenCalledTimes(1);
      expect(posts(fetchMock, "/update/apply")).toHaveLength(0);

      // A prompt that goes through is followed by the request.
      prepareUpdate.mockImplementation(async () => {
        order.push("prepare");
        return { ok: true, app: "installed" };
      });
      fireEvent.click(screen.getByRole("button", { name: "Update to v0.5.0" }));
      await waitFor(() => expect(posts(fetchMock, "/update/apply")).toHaveLength(1));
      expect(order).toEqual(["prepare", "prepare"]);
    } finally {
      delete window.mads;
      resetAppUpdateForTests();
    }
  });

  it("in the app, the ready app package is part of the one button, not a second one", async () => {
    const withApp = supervised({
      stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 },
      app: { kind: "deb", action: "install", staged_version: "v0.5.0", target_version: "v0.5.0" },
    });
    stubRouter({ check: newer, status: withApp });
    window.mads = {
      app: { info: vi.fn().mockResolvedValue({ kind: "deb", version: "0.1.0", shellApi: 1, canInstall: true }), installStaged: vi.fn(), relaunch: vi.fn() },
    } as Window["mads"];
    resetAppUpdateForTests();
    try {
      render(<AboutSection config={makeConfig()} />);
      await screen.findByText(/^App$/);
      await screen.findByRole("button", { name: "Update to v0.5.0" });
      expect(screen.queryByRole("button", { name: "Install app update" })).toBeNull();
      expect(screen.queryByTestId("app-update-state")).toBeNull();
    } finally {
      delete window.mads;
      resetAppUpdateForTests();
    }
  });

  it("no mads up: the can't-update-here text and no button", async () => {
    const staged: UpdateStatus = { ...fixtureUpdateStatus, stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 }, supervisor: { present: false, switch: null } };
    stubRouter({ check: newer, status: staged });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByTestId("update-status").textContent).toMatch(/this mads can't switch to it/));
    expect(screen.queryByRole("button", { name: /Update to/ })).toBeNull();
  });

  it("a dev build is explained, with no buttons", async () => {
    stubRouter({
      check: { current_version: "x", update_available: false, dev_build: true, detail: "This is a dev build; updates are for releases." },
      status: fixtureUpdateStatus,
    });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText(/dev build; updates are for releases/)).toBeTruthy());
    expect(screen.queryByRole("button", { name: /Update to|Download/ })).toBeNull();
  });

  it("a rolled-back update shows as an error", async () => {
    const rolled: UpdateStatus = {
      ...fixtureUpdateStatus,
      supervisor: { present: true, switch: { phase: "rolled_back", to: "v0.5.0", from: "v0.4.0", detail: "never became healthy", at: "" } },
    };
    stubRouter({ check: { current_version: "v0.4.0", update_available: false }, status: rolled });
    render(<AboutSection config={makeConfig()} />);
    const line = await waitFor(() => screen.getByTestId("update-status"));
    await waitFor(() => expect(line.textContent).toContain("never became healthy"));
    expect(line.getAttribute("data-tone")).toBe("bad");
  });

  it("edits the manifest URL, with the default as the placeholder", async () => {
    stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    const config = makeConfig({ draft: devDraft });
    render(<AboutSection config={config} />);
    const field = (await screen.findByLabelText("Update manifest URL")) as HTMLInputElement;
    expect(field.placeholder).toBe("https://github.com/DrewGitsIt/mads/releases/latest/download/manifest.json");

    fireEvent.change(field, { target: { value: " https://example.test/rc/manifest.json " } });
    fireEvent.blur(field);
    expect(config.saveFields).toHaveBeenCalledWith({ update_feed_url: "https://example.test/rc/manifest.json" });
  });

  it("hides the manifest URL unless the developer flag is on", async () => {
    stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    const { unmount } = render(<AboutSection config={makeConfig()} />);
    await screen.findByText(/orchestrates multi-agent/i);
    expect(screen.queryByLabelText("Update manifest URL")).toBeNull();
    unmount();
    render(<AboutSection config={makeConfig({ draft: devDraft })} />);
    expect(await screen.findByLabelText("Update manifest URL")).toBeTruthy();
  });

  it("renders About copy", () => {
    stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    render(<AboutSection config={makeConfig()} />);
    expect(screen.getByText(/orchestrates multi-agent/i)).toBeTruthy();
  });
  const longNotes = Array.from({ length: 22 }, (_, i) => `- change ${i + 1}`).join("\n");
  const noteLines = () => Array.from(screen.getByTestId("release-notes").querySelectorAll("li"), (li) => li.textContent);

  it("previews the first 4 lines of long notes and expands the rest on '+ N more'", async () => {
    stubRouter({ check: { ...newer, notes: longNotes }, status: supervised() });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByTestId("release-notes")).toBeTruthy());
    expect(noteLines()).toEqual(["change 1", "change 2", "change 3", "change 4"]);
    fireEvent.click(screen.getByRole("button", { name: "+ 18 more" }));
    expect(noteLines()).toHaveLength(22);
    expect(screen.queryByRole("button", { name: /more$/ })).toBeNull();
  });

  it("links the release page for a custom release manifest, and omits it for a mirror", async () => {
    const custom = supervised({ manifest_url: "https://github.com/DrewGitsIt/mads/releases/download/v0.5.0-rc.1/manifest.json" });
    stubRouter({ check: newer, status: custom });
    const { unmount } = render(<AboutSection config={makeConfig()} />);
    const link = (await screen.findByRole("link", { name: "What’s new in v0.5.0 →" })) as HTMLAnchorElement;
    expect(link.href).toBe("https://github.com/DrewGitsIt/mads/releases/tag/v0.5.0-rc.1");
    unmount();
    setUpdateStatus(null);
    stubRouter({ check: newer, status: supervised({ manifest_url: "https://mirror.example/mads/manifest.json" }) });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByTestId("release-notes")).toBeTruthy());
    expect(screen.queryByRole("link", { name: /What’s new in/ })).toBeNull();
  });

  it("after an update, What's new notes come from the saved check and open when asked for", async () => {
    const updated: UpdateStatus = {
      ...fixtureUpdateStatus,
      current_version: "0.1.0-dev",
      newest_known: { version: "v0.1.0-dev", checked_at: "", manifest_url: "u", notes: "- a\n- b" },
    };
    stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: updated });
    requestNotesFocus();
    render(<AboutSection config={makeConfig()} />);
    const summary = await screen.findByText("What’s new in v0.1.0-dev");
    await waitFor(() => expect(summary.closest("details")?.open).toBe(true));
    expect(noteLines()).toEqual(["a", "b"]);
  });

  it("has the automatic check switch: on unless explicitly off, and saves a change", async () => {
    stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    const config = makeConfig();
    const { unmount } = render(<AboutSection config={config} />);
    const sw = screen.getByRole("switch", { name: "Check for updates automatically" });
    expect(sw.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(sw);
    expect(config.saveFields).toHaveBeenCalledWith({ update_auto_check: false });
    unmount();
    render(<AboutSection config={makeConfig({ draft: { ...fixtureConfig, update_auto_check: false } })} />);
    expect(screen.getByRole("switch", { name: "Check for updates automatically" }).getAttribute("aria-checked")).toBe("false");
  });

  it("has the automatic download switch: on unless explicitly off, and saves a change", async () => {
    stubRouter({ check: { current_version: "0.1.0-dev", update_available: false }, status: fixtureUpdateStatus });
    const config = makeConfig();
    const { unmount } = render(<AboutSection config={config} />);
    const sw = screen.getByRole("switch", { name: "Download updates automatically" });
    expect(sw.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(sw);
    expect(config.saveFields).toHaveBeenCalledWith({ update_auto_download: false });
    unmount();
    render(<AboutSection config={makeConfig({ draft: { ...fixtureConfig, update_auto_download: false } })} />);
    expect(screen.getByRole("switch", { name: "Download updates automatically" }).getAttribute("aria-checked")).toBe("false");
  });

});

describe("appLabel", () => {
  it("names the app shell's own version and kind", async () => {
    const { appLabel } = await import("./AboutSection");
    expect(appLabel({ kind: "appimage", version: "0.1.0-rc.5", shellApi: 1, canInstall: true })).toBe("0.1.0-rc.5 (AppImage)");
    expect(appLabel({ kind: "deb", version: "0.1.0-rc.5", shellApi: 1, canInstall: true })).toBe("0.1.0-rc.5 (deb)");
  });
});
