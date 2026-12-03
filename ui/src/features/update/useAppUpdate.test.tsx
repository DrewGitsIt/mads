import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AppBridge, AppInfo } from "../../platform/appBridge";
import { router } from "../../router/client";
import { fixtureUpdateStatus } from "../../router/fixtures";
import type { UpdateAppStatus, UpdateStatus } from "../../router/types";
import { setUpdateStatus } from "../settings/state/updateStore";
import { resetAppUpdateForTests, useAppUpdate } from "./useAppUpdate";

const appimage: AppInfo = { kind: "appimage", version: "0.1.0", shellApi: 1, canInstall: true };
const deb: AppInfo = { ...appimage, kind: "deb" };

const status = (app: Partial<UpdateAppStatus>, over: Partial<UpdateStatus> = {}): UpdateStatus => ({
  ...structuredClone(fixtureUpdateStatus),
  current_version: "v0.1.0",
  app: { kind: "appimage", action: "install", staged_version: "v0.2.0", target_version: "v0.2.0", ...app },
  ...over,
});

const flush = () => act(async () => void (await Promise.resolve()));

function setBridge(info: AppInfo | null, over: Partial<AppBridge> = {}) {
  const bridge: AppBridge = {
    info: vi.fn().mockResolvedValue(info),
    installStaged: vi.fn().mockResolvedValue({ ok: true, version: "v0.2.0" }),
    relaunch: vi.fn().mockResolvedValue(undefined),
    ...over,
  };
  window.mads = { app: bridge } as Window["mads"];
  return bridge;
}

describe("useAppUpdate", () => {
  let requiredShellApi = 1;
  beforeEach(() => {
    resetAppUpdateForTests();
    setUpdateStatus(null);
    requiredShellApi = 1;
    vi.spyOn(router, "getVersion").mockImplementation(async () => ({ version: "v0.1.0", dirty: false, stamped: true, shell_api: requiredShellApi }));
    vi.spyOn(router, "getUpdateStatus").mockResolvedValue(status({ action: "relaunch" }));
    vi.spyOn(router, "stageUpdate").mockResolvedValue(status({ action: "install" }));
  });
  afterEach(() => {
    delete window.mads;
    vi.restoreAllMocks();
  });

  it("shows nothing in a browser tab", async () => {
    const { result } = renderHook(() => useAppUpdate(status({ action: "install" })));
    await flush();
    expect(result.current.state.kind).toBe("none");
  });

  it("an AppImage installs by itself once the services run its version, then offers the relaunch", async () => {
    const bridge = setBridge(appimage);
    const { result } = renderHook(() => useAppUpdate(status({ action: "install" }, { current_version: "v0.2.0" })));
    await flush();
    await flush();
    expect(bridge.installStaged).toHaveBeenCalledTimes(1);
    // The status is re-read after the install: the Update Service sees the file on disk.
    expect(router.getUpdateStatus).toHaveBeenCalled();
    expect(result.current.state.kind).toBe("ready"); // until that status arrives through the store
  });

  it("an AppImage waits while the services are still on the old version", async () => {
    const bridge = setBridge(appimage);
    const { result } = renderHook(() => useAppUpdate(status({ action: "install" })));
    await flush();
    expect(bridge.installStaged).not.toHaveBeenCalled();
    expect(result.current.state).toMatchObject({ kind: "ready", mode: "auto" });
  });

  it("installs an AppImage at once when the services need a newer app, and only once", async () => {
    const bridge = setBridge(appimage, { installStaged: vi.fn().mockResolvedValue({ ok: false, reason: "failed", message: "boom" }) });
    const { result, rerender } = renderHook(() => useAppUpdate(status({ action: "install", needs_newer_app: true })));
    await flush();
    await flush();
    rerender();
    await flush();
    expect(bridge.installStaged).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ kind: "needs_newer", step: "install", detail: "boom" });
  });

  it("a deb waits for the click; a cancelled install says so and keeps the way out", async () => {
    const bridge = setBridge(deb, { installStaged: vi.fn().mockResolvedValue({ ok: false, reason: "cancelled", message: "x" }) });
    const { result } = renderHook(() => useAppUpdate(status({ kind: "deb", action: "install" }, { current_version: "v0.2.0" })));
    await flush();
    expect(bridge.installStaged).not.toHaveBeenCalled();
    expect(result.current.state.kind).toBe("ready");
    await act(async () => result.current.act("install_app"));
    await flush();
    expect(bridge.installStaged).toHaveBeenCalledTimes(1);
    expect(result.current.state).toMatchObject({ kind: "failed", message: "The install was cancelled; the app wasn't changed." });
    expect(result.current.view?.actions).toEqual(["release_page"]);
  });

  it("the services requiring a newer shell than this one needs a newer app, even with no staged package", async () => {
    requiredShellApi = 2;
    setBridge(deb);
    const { result } = renderHook(() => useAppUpdate(status({ kind: "deb", action: "" })));
    await flush();
    await flush();
    expect(result.current.state).toMatchObject({ kind: "needs_newer", step: "manual" });
    expect(result.current.view?.title).toBe("This version of mads needs a newer app");
  });

  it("relaunch goes through the bridge; the release page opens in the browser", async () => {
    const bridge = setBridge(deb);
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    const { result } = renderHook(() => useAppUpdate(status({ kind: "deb", action: "relaunch", release_url: "https://example.test/r" })));
    await flush();
    await act(async () => result.current.act("relaunch"));
    expect(bridge.relaunch).toHaveBeenCalledTimes(1);
    expect(result.current.state.kind).toBe("relaunching");
    const failed = renderHook(() => useAppUpdate(status({ kind: "deb", action: "", failed: true, detail: "nope", release_url: "https://example.test/r" })));
    await flush();
    failed.result.current.act("release_page");
    expect(open).toHaveBeenCalledWith("https://example.test/r", "_blank", "noreferrer");
  });

  it("downloads the app package on request", async () => {
    setBridge(deb);
    const { result } = renderHook(() => useAppUpdate(status({ kind: "deb", action: "download" })));
    await flush();
    await act(async () => result.current.act("download_app"));
    expect(router.stageUpdate).toHaveBeenCalledTimes(1);
  });
});
