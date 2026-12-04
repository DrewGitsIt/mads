import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AboutSection } from "./AboutSection";
import { fixtureConfig, fixtureUpdateStatus, fixtureVersionInfo } from "../../../router/fixtures";
import { setUpdateStatus } from "../state/updateStore";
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
    await waitFor(() => expect(screen.getByText("0.1.0-dev")).toBeTruthy());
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

  it("offers the update with collapsible notes and the app notice, then downloads it", async () => {
    const fetchMock = stubRouter({ check: newer, status: fixtureUpdateStatus });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText("Update available v0.5.0")).toBeTruthy());
    expect(screen.getByText("Release notes")).toBeTruthy();
    const link = screen.getByRole("link", { name: /see the release/i }) as HTMLAnchorElement;
    expect(link.href).toBe(newer.app_release_url);

    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(screen.getByText("Downloading v0.5.0…")).toBeTruthy());
    expect(posts(fetchMock, "/update/stage")).toHaveLength(1);
    expect(screen.getByLabelText("Download progress")).toBeTruthy();
  });

  it("staged: Restart when idle requests it, shows who is working, and Later withdraws", async () => {
    const staged: UpdateStatus = { ...fixtureUpdateStatus, stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 } };
    const fetchMock = stubRouter({ check: newer, status: staged });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText("v0.5.0 is ready.")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "Restart when idle" }));
    await waitFor(() => expect(screen.getByText("v0.5.0 restarts when idle (2 working)")).toBeTruthy());
    const apply = fetchMock.mock.calls.find((c) => String(c[0]).endsWith("/update/apply") && c[1]?.method === "POST");
    expect(JSON.parse(String(apply?.[1]?.body))).toEqual({ mode: "when_idle" });
    expect(screen.getByRole("button", { name: "Restart now" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Later" }));
    await waitFor(() => expect(screen.getByText("v0.5.0 is ready.")).toBeTruthy());
  });

  it("in the app, a downloaded deb offers its install button; in a browser tab the release link stays", async () => {
    const withApp: UpdateStatus = {
      ...fixtureUpdateStatus,
      stage: { phase: "staged", version: "v0.5.0", done: 0, total: 0 },
      app: { kind: "deb", action: "install", staged_version: "v0.5.0", target_version: "v0.5.0" },
    };
    stubRouter({ check: newer, status: withApp });
    const installStaged = vi.fn().mockResolvedValue({ ok: true, version: "v0.5.0" });
    window.mads = {
      app: { info: vi.fn().mockResolvedValue({ kind: "deb", version: "0.1.0", shellApi: 1, canInstall: true }), installStaged, relaunch: vi.fn() },
    } as Window["mads"];
    resetAppUpdateForTests();
    try {
      render(<AboutSection config={makeConfig()} />);
      await waitFor(() => expect(screen.getByTestId("app-update-status").textContent).toMatch(/mads app v0\.5\.0 is ready to install\. Installing asks for your administrator password\./));
      expect(screen.queryByRole("link", { name: /see the release/i })).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Install app update" }));
      await waitFor(() => expect(installStaged).toHaveBeenCalledTimes(1));
    } finally {
      delete window.mads;
      resetAppUpdateForTests();
    }
  });

  it("a dev build is explained, with no buttons", async () => {
    stubRouter({
      check: { current_version: "x", update_available: false, dev_build: true, detail: "This is a dev build; updates are for releases." },
      status: fixtureUpdateStatus,
    });
    render(<AboutSection config={makeConfig()} />);
    await waitFor(() => expect(screen.getByText(/dev build; updates are for releases/)).toBeTruthy());
    expect(screen.queryByRole("button", { name: "Download" })).toBeNull();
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
});

describe("appLabel", () => {
  it("names the app shell's own version and kind", async () => {
    const { appLabel } = await import("./AboutSection");
    expect(appLabel({ kind: "appimage", version: "0.1.0-rc.5", shellApi: 1, canInstall: true })).toBe("0.1.0-rc.5 (AppImage)");
    expect(appLabel({ kind: "deb", version: "0.1.0-rc.5", shellApi: 1, canInstall: true })).toBe("0.1.0-rc.5 (deb)");
  });
});
