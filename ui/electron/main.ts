import {
  app,
  BrowserWindow,
  clipboard,
  dialog,
  ipcMain,
  Menu,
  MenuItemConstructorOptions,
  MessageChannelMain,
  nativeImage,
  Notification,
  powerMonitor,
  session,
  shell,
  Tray,
  utilityProcess,
  type UtilityProcess,
  type WebContents,
} from "electron";
import { existsSync, promises as fsp, unwatchFile, watchFile } from "node:fs";
import { join } from "node:path";
import { classifyNavigation, isReload } from "./externalLinks";
import { registerLinkHandlers } from "./linkOpener";
import { bearerInjector, readTokenChecked, routerFilter, tokenPath } from "./localToken";
import { NotificationController, SessionOpener } from "./notifications";
import { PresenceReporter, watchWindowActivity, windowIsActive, type PresenceFocus } from "./presenceReporter";
import { ShellRegistryCache } from "./pty/shellRegistryCache";
import type { ShellActivity, ShellInfo } from "./pty/shellHostCore";
import { HostRequests } from "./pty/hostRequests";
import { describeBusyShells, INSPECT_TIMEOUT_MS, QuitGuard } from "./pty/quitGuard";
import {
  appInfoDto,
  appEnvVars,
  defaultMacDeps,
  detectApp,
  debHelperTrusted,
  DEB_HELPER_PATH,
  dpkgVersion,
  installStagedApp,
  listStagedApps,
  normalizeVersion,
  pickPreviousDeb,
  pickStaged,
  runProcess,
  sha256File,
  type InstallOutcome,
} from "./appUpdate";
import {
  fileLoginDeps,
  getLoginState,
  loginSupport,
  onLastWindowClosed,
  PREFS_FILE,
  quitToTrayOn,
  readPrefs,
  reconcileLogin,
  relaunchArgs,
  setLogin,
  startsHidden,
  trayNotice,
  trayPlace,
  writePrefs,
  type BackgroundPrefs,
  type BackgroundState,
  type LoginDeps,
} from "./background";
import { planRelaunch, startRelaunch, type RelaunchPlan } from "./relaunch";
import { planWatchedRelaunch } from "./relaunchWatch";
import { planWatchedDebRelaunch, planWatchedMacRelaunch } from "./relaunchWatchPlatforms";
import {
  appWritable,
  parseUpState,
  prepareUpdate,
  realProbes,
  relaunchLogPath,
  shellReadyPath,
  stagedInstalled,
  takeUpdateFailureNotice,
  UpdateCoordinator,
  updateFailurePath,
  writeShellReady,
} from "./updateFlow";
import { bootstrapServices, errorPageHtml, madsHome, RESTART_HREF, startingPageHtml, stopUp, stoppedPageHtml } from "./services";
import { wantsSingleInstanceLock } from "./singleInstance";
import { UpSupervisor } from "./upSupervisor";

const DEV_SERVER_URL = process.env.VITE_DEV_SERVER_URL;
// Same env var the renderer's own RouterClient reads (see ui/src/router/client.ts)
// so a single override points both processes at a non-default Router.
// A packaged app replaces it with the URL `mads up` reports (startServices).
let ROUTER_BASE_URL = process.env.VITE_ROUTER_URL ?? "http://localhost:17373";

// The window/taskbar icon on Linux, and the macOS Dock icon when launched
// through the stock Electron.app (`npm --prefix ui start`) rather than
// app.sh's branded mads.app. Regenerate with scripts/make-icon.mjs.
const ICON_PNG = join(__dirname, "..", "assets", "icon", "mads.png");

// "mads" in the app menu (About/Hide/Quit mads) and Linux's WM_CLASS. The
// Dock label and menu-bar title come from the bundle, not from here — see
// mads_brand_app in scripts/ensure-electron.sh. Renaming would also move the
// data directory, so pin it where package.json's "name" has always put it:
// localStorage (shell dock state, graph positions, unseen markers) lives there.
// MADS_USER_DATA_DIR moves it (the e2e Electron journey uses a scratch dir,
// never the user's real one).
app.setPath("userData", process.env.MADS_USER_DATA_DIR || join(app.getPath("appData"), "mads-ui"));
app.setName("mads");

// One app per data directory (singleInstance.ts says which runs lock). A second
// launch hands over to the first, which comes forward; this one exits before it
// starts any services. A Relaunch (relaunch.ts) starts the new app only after
// the old pid is gone, so its lock is free by then.
const holdsLock = !wantsSingleInstanceLock({ packaged: app.isPackaged, userDataOverride: process.env.MADS_USER_DATA_DIR }) || app.requestSingleInstanceLock();
if (!holdsLock) {
  app.quit();
} else {
  app.on("second-instance", () => {
    console.log("mads: another launch asked for this window; bringing it forward");
    focusExistingWindow();
  });
}

// Trimmed replacement for Electron's stock File/Edit/View/Window/Help menu,
// which is out of theme and mostly dead weight for this app. We still need a
// real Menu template (not Menu.setApplicationMenu(null)) because the edit
// roles below are what wire up Cmd/Ctrl+C/V/X/A/Z in text inputs, and macOS
// keeps a menu bar by platform convention.
const menuTemplate: MenuItemConstructorOptions[] = [
  ...(process.platform === "darwin"
    ? [{ role: "appMenu" } as MenuItemConstructorOptions]
    : []),
  {
    label: "File",
    submenu: [{ role: "quit" }],
  },
  {
    label: "Edit",
    submenu: [
      { role: "undo" },
      { type: "separator" },
      { role: "cut" },
      { role: "copy" },
      { role: "paste" },
      { role: "selectAll" },
    ],
  },
  {
    label: "View",
    submenu: [{ role: "reload" }, { role: "toggleDevTools" }],
  },
];

Menu.setApplicationMenu(Menu.buildFromTemplate(menuTemplate));

// App-wide, registered once: ipcMain.handle throws on a second registration
// for the same channel, so anything here must not live in createWindow
// (macOS re-runs it from "activate" after the last window closes).
function registerAppHandlers(): void {
  // Native right-click menu for the docked/terminal shell (TerminalView).
  // Resolves the clicked item, or null if the menu was dismissed without one
  // — the renderer performs the actual copy/paste/select/clear since only it
  // holds the xterm Terminal instance and the text under selection.
  ipcMain.handle(
    "contextMenu:terminal",
    (event, state: { hasSelection: boolean }) =>
      new Promise<"copy" | "paste" | "selectAll" | "clear" | null>((resolve) => {
        // Menu.popup's callback always fires once the menu closes, including
        // right after a successful item click — guard against resolving twice.
        let settled = false;
        const resolveOnce = (action: "copy" | "paste" | "selectAll" | "clear" | null) => {
          if (settled) return;
          settled = true;
          resolve(action);
        };
        const template: MenuItemConstructorOptions[] = [
          { label: "Copy", enabled: state.hasSelection, click: () => resolveOnce("copy") },
          { label: "Paste", click: () => resolveOnce("paste") },
          { type: "separator" },
          { label: "Select All", click: () => resolveOnce("selectAll") },
          { label: "Clear", click: () => resolveOnce("clear") },
        ];
        const parent = BrowserWindow.fromWebContents(event.sender);
        Menu.buildFromTemplate(template).popup({
          window: parent ?? undefined,
          callback: () => resolveOnce(null),
        });
      }),
  );

  // Clipboard access for the terminal's copy/paste, routed through main's
  // (unsandboxed) `clipboard` module — see preload.ts's `clipboard` namespace
  // for why this isn't just called directly from the preload script.
  ipcMain.handle("clipboard:read-text", () => clipboard.readText());
  ipcMain.handle("clipboard:write-text", (_event, text: string) => {
    clipboard.writeText(text);
  });

  ipcMain.handle("badge:set-count", (_event, count: number) => {
    app.setBadgeCount(count);
  });

  // The session open in the window (and the peer hosting it), for presence.
  ipcMain.handle("presence:set-focus", (event, focus: PresenceFocus | null) => {
    if (!fromAppPage(event)) return;
    const valid =
      focus && typeof focus.session === "string" && focus.session !== "" && (focus.peer === undefined || typeof focus.peer === "string");
    presence.setFocus(valid ? { session: focus.session, ...(focus.peer ? { peer: focus.peer } : {}) } : null);
  });

  // The session a clicked notification asked for, if the page wasn't there to hear it.
  ipcMain.handle("notifications:take-pending-open", (event) => (fromAppPage(event) ? sessionOpener.takePending() : null));

  // Native folder chooser for every "where on disk" field (PathField). The
  // renderer can't get an absolute path any other way: a browser directory
  // input only ever exposes relative names.
  ipcMain.handle(
    "dialog:pick-directory",
    async (event, options?: { title?: string; defaultPath?: string }) => {
      const parent = BrowserWindow.fromWebContents(event.sender);
      const dialogOptions: Electron.OpenDialogOptions = {
        title: options?.title,
        defaultPath: options?.defaultPath,
        properties: ["openDirectory", "createDirectory"],
      };
      const result = parent
        ? await dialog.showOpenDialog(parent, dialogOptions)
        : await dialog.showOpenDialog(dialogOptions);
      return result.canceled ? null : (result.filePaths[0] ?? null);
    },
  );

  registerShellBroker();
  registerLinkHandlers({ routerBaseUrl: ROUTER_BASE_URL, userDataDir: app.getPath("userData"), routerToken: () => currentToken });
}

// The local front door (docs/LOCAL-FRONT-DOOR-DESIGN.md H7): main reads the
// install token (with the services' mode and owner checks) and adds it as
// `Authorization: Bearer` to the window's requests to the Router — fetch,
// EventSource, <img>, downloads alike — below the page, with webRequest
// filtered to the Router's origin. Page code can't read a header added
// there; nothing token-shaped reaches the renderer. The token is cached here
// and re-read when the file changes (`mads token rotate`). In dev
// (VITE_DEV_SERVER_URL) the page talks to the Vite dev server, whose proxy
// adds nothing; set VITE_ROUTER_URL to the Router and the page calls it
// directly, through this hook.
let currentToken = "";
let tokenProblem: string | undefined;

function loadToken(): void {
  const { token, why } = readTokenChecked();
  currentToken = token;
  tokenProblem = token ? undefined : why;
  if (why) console.warn(`mads: ${why}; the Router will refuse this window until that's fixed`);
}

function followTokenRotation(): void {
  const path = tokenPath();
  watchFile(path, { interval: 2000 }, () => loadToken());
  app.on("will-quit", () => unwatchFile(path));
}

function injectRouterBearer(): void {
  session.defaultSession.webRequest.onBeforeSendHeaders(
    routerFilter(ROUTER_BASE_URL),
    bearerInjector(ROUTER_BASE_URL, () => currentToken),
  );
  // The 401 screen names the file mads couldn't use.
  ipcMain.handle("auth:token-path", () => ({ path: tokenPath(), problem: tokenProblem }));
}

// The shell host (docs/SHELL-DOCK-DESIGN.md D1) is a utilityProcess that owns
// every dock shell and node-pty with it. Main only brokers: it forks the host
// on first need and hands each window's preload one end of a MessageChannel
// whose other end goes to the host, so shell traffic never passes through
// main. A window asks for its port ("shell:connect") the first time its
// preload uses window.mads.shell — after a reload that is a fresh preload, so
// the reloaded page simply connects again.
let shellHost: UtilityProcess | undefined;
// Windows holding a port to the current host, by webContents id.
const shellClients = new Map<number, WebContents>();
// webContents whose lifecycle we already watch (hook once, not per connect).
const watchedForShells = new WeakSet<WebContents>();

// Which shells exist, as last reported by the host. Windows read it from here
// (shell:list) and hear changes as shell:changed, so asking never forks the
// host: no host means no shells.
const shellRegistry = new ShellRegistryCache((shells: ShellInfo[]) => {
  for (const win of BrowserWindow.getAllWindows()) {
    if (!win.webContents.isDestroyed()) win.webContents.send("shell:changed", shells);
  }
});

// How long quit waits for the host to hang up its shells before killing it anyway.
const END_ALL_TIMEOUT_MS = 1000;

// Quit-time requests to the host (what is running; end every shell), answered
// over the parent port. Created with the host; see hostRequests.ts.
let hostRequests: HostRequests | undefined;

/** Hangs up every shell and its jobs, waiting briefly for the host's ack, then stops the host. */
async function stopShellHost(): Promise<void> {
  if (!shellHost) return;
  await hostRequests?.request("end-all", END_ALL_TIMEOUT_MS);
  shellHost?.kill();
}

// D7: quitting with something running in a shell asks first (quitGuard.ts).
const quitGuard = new QuitGuard({
  hostRunning: () => shellHost !== undefined,
  inspect: async () => (await hostRequests?.request<ShellActivity[]>("inspect", INSPECT_TIMEOUT_MS)) ?? [],
  confirm: async (busy) => {
    const win = BrowserWindow.getAllWindows()[0];
    const options: Electron.MessageBoxOptions = {
      type: "warning",
      buttons: ["Quit and end them", "Cancel"],
      defaultId: 1,
      cancelId: 1,
      message:
        busy.length === 1
          ? "A shell still has something running"
          : `${busy.length} shells still have something running`,
      detail: `${describeBusyShells(busy)}\n\nQuitting ends these shells and stops what they are running.`,
    };
    const result = win ? await dialog.showMessageBox(win, options) : await dialog.showMessageBox(options);
    return result.response === 0;
  },
  killHost: stopShellHost,
  quit: () => app.quit(),
});

function ensureShellHost(): UtilityProcess {
  if (shellHost) return shellHost;
  const host = utilityProcess.fork(join(__dirname, "pty", "shellHost.js"), [], {
    serviceName: "mads-shell-host",
  });
  shellHost = host;
  hostRequests = new HostRequests((message) => host.postMessage(message));
  host.on(
    "message",
    (message: { type?: string; shells?: ShellInfo[] | ShellActivity[]; requestId?: number }) => {
      if (shellHost !== host) return;
      if (message.type === "shells-changed" && message.shells) {
        shellRegistry.set(message.shells as ShellInfo[]);
      } else if (message.type === "inspect-result" && message.requestId !== undefined) {
        hostRequests?.reply(message.requestId, message.shells ?? []);
      } else if (message.type === "end-all-done" && message.requestId !== undefined) {
        hostRequests?.reply(message.requestId, true);
      }
    },
  );
  host.on("exit", () => {
    if (shellHost !== host) return;
    // Nobody is going to answer a pending quit-time request now.
    hostRequests?.failAll();
    shellRegistry.clear();
    // Its shells died with it. Tell every window that held a port so the dock
    // can say so; the next shell:connect forks a fresh host.
    shellHost = undefined;
    for (const wc of shellClients.values()) {
      if (!wc.isDestroyed()) wc.send("shell:host-exited");
    }
    shellClients.clear();
  });
  return host;
}

/** Tells the host this window's view is gone: its shells detach but keep running. */
function releaseShellWindow(windowId: number): void {
  if (!shellClients.delete(windowId)) return;
  shellHost?.postMessage({ type: "window-gone", windowId });
}

function watchShellWindow(wc: WebContents): void {
  if (watchedForShells.has(wc)) return;
  watchedForShells.add(wc);
  const windowId = wc.id; // not readable once destroyed
  // A reload needs nothing here: the old page's port closes as its document
  // goes away, and the host drops it (shellHost.ts, port "close"). Don't
  // release on did-start-navigation — it fires before will-navigate gets to
  // cancel a link click, which cut the window off from its shells while the
  // page stayed put.
  wc.on("render-process-gone", () => releaseShellWindow(windowId));
  wc.on("destroyed", () => releaseShellWindow(windowId));
}

function registerShellBroker(): void {
  ipcMain.handle("shell:list", () => shellRegistry.get());

  ipcMain.handle("shell:connect", (event) => {
    const wc = event.sender;
    const host = ensureShellHost();
    watchShellWindow(wc);
    const { port1, port2 } = new MessageChannelMain();
    shellClients.set(wc.id, wc);
    host.postMessage({ type: "connect", windowId: wc.id }, [port1]);
    wc.postMessage("shell:port", null, [port2]);
  });

  // Don't leave the host (and its shells) to the OS's mercy at quit — but ask
  // first when a shell is busy.
  app.on("before-quit", (event) => quitGuard.handleBeforeQuit(event));
}

// The packaged app's services (ui/electron/services.ts): installed from the
// app's resources into $MADS_HOME/versions, then started with `mads up`,
// which stops them when this process closes its stdin. A dev run (not
// packaged) expects the services to be up already, as before;
// MADS_APP_NO_SERVICES=1 does the same for a packaged app (tests).
// Watches the `mads up` child: if it goes away on its own the window says so
// and offers to start it again (upSupervisor.ts).
const supervisor = new UpSupervisor({
  start: restartServices,
  showStopped: (reason) => showServicesPage(stoppedPageHtml(reason, join(madsHome(), "logs"))),
  showStarting: () => showServicesPage(startingPageHtml()),
  showApp: () => {
    loadToken(); // a restart may have written a new one
    for (const win of BrowserWindow.getAllWindows()) void win.loadURL(DEV_SERVER_URL ?? ROUTER_BASE_URL);
  },
  log: (m) => console.error(`mads: ${m}`),
});

// What this shell is (AppImage, deb, mac bundle, or none), told to `mads up`
// so the Update Service stages the matching package, and offered to the
// window through the `app` bridge (docs/RELEASES-DESIGN.md R4b).
const appIdentity = detectApp({
  platform: process.platform,
  packaged: app.isPackaged,
  env: process.env,
  execPath: process.execPath,
  version: app.getVersion(),
});

// Whether an IPC call comes from the app's own page (the Router's origin, or
// the dev server's): installing software is not for any other frame.
function fromAppPage(event: Electron.IpcMainInvokeEvent): boolean {
  const url = event.senderFrame?.url;
  if (!url) return false;
  try {
    const origin = new URL(url).origin;
    return origin === new URL(ROUTER_BASE_URL).origin || (!!DEV_SERVER_URL && origin === new URL(DEV_SERVER_URL).origin);
  } catch {
    return false;
  }
}

let appInstalling = false;

/** Installs what the Update Service staged for this app, one install at a time. Asynchronous throughout; never on quit. */
async function installStagedNow(): Promise<InstallOutcome> {
  if (appInstalling) return { ok: false, reason: "failed", message: "An app update is already installing." };
  appInstalling = true;
  try {
    return await installStagedApp(appIdentity, {
      home: madsHome(),
      deb: { run: runProcess, installedVersion: dpkgVersion, helperTrusted: debHelperTrusted },
      mac: defaultMacDeps(join(madsHome(), "staged", "app-unpack")),
      log: (m) => console.log(`mads: ${m}`),
    });
  } finally {
    appInstalling = false;
  }
}

// What is on disk, as the one-click flow (updateFlow.ts) judges it.
const diskProbes = realProbes(
  (bundle) => defaultMacDeps(join(madsHome(), "staged", "app-unpack")).bundleVersion(bundle),
  dpkgVersion,
  sha256File,
);
const newestStaged = async () => pickStaged(await listStagedApps(madsHome()), appIdentity.kind, appIdentity.version);

function registerAppUpdateHandlers(): void {
  ipcMain.handle("app:info", (event) => (fromAppPage(event) ? appInfoDto(appIdentity) : null));

  // Installs what the Update Service staged for this app. Nothing comes from
  // the page: not a path, not a version.
  ipcMain.handle("app:install-staged", async (event): Promise<InstallOutcome> => {
    if (!fromAppPage(event)) return { ok: false, reason: "failed", message: "Not allowed from this page." };
    return installStagedNow();
  });

  // What has to happen at the Update click, before the wait for idle and the
  // countdown: the deb's pkexec and an unwritable mac bundle's admin dialog
  // (updateFlow.ts prepareUpdate). Nothing prompts after the click. Takes no
  // arguments, like the install.
  ipcMain.handle("app:prepare-update", async (event) => {
    if (!fromAppPage(event)) return { ok: false, reason: "failed", message: "Not allowed from this page." };
    return prepareUpdate(appIdentity, {
      staged: newestStaged,
      installed: (s) => stagedInstalled(appIdentity, s, diskProbes),
      writable: () => appWritable(appIdentity, diskProbes),
      install: installStagedNow,
      log: (m) => console.log(`mads: ${m}`),
    });
  });

  // Quit (which stops the services first, as always) and start the app again.
  // An AppImage can't use app.relaunch(): its relauncher runs from the mount,
  // which is gone once this instance exits (relaunch.ts), so a helper outside
  // it starts the new instance after the services are down.
  ipcMain.handle("app:relaunch", (event) => {
    if (!fromAppPage(event)) return;
    const plan = planRelaunch({
      app: appIdentity,
      pid: process.pid,
      execPath: process.execPath,
      argv: relaunchArgs(process.argv.slice(1)),
      env: process.env,
      resourcesPath: process.resourcesPath,
      shell: existsSync("/bin/bash") ? "/bin/bash" : "/bin/sh",
    });
    if (plan) pendingRelaunch = plan;
    else app.relaunch({ args: relaunchArgs(process.argv.slice(1)) });
    app.quit();
  });

  // Reload this window from main. The page's own location.reload() is a
  // will-navigate that shells older than this fix cancel; this goes around it.
  ipcMain.handle("app:reload", (event) => {
    if (!fromAppPage(event)) return;
    event.sender.reloadIgnoringCache();
  });
}
// Settings › General's Start on login and Quit to tray (background.ts): this
// device's shell only, never the Router's config, so nothing on the mesh can
// reach them. The prefs file sits in the app's data directory.
let prefs: BackgroundPrefs = {};
const loginKind = loginSupport(appIdentity, process.platform, process.execPath);
const loginDeps: LoginDeps = {
  macGet: () => app.getLoginItemSettings(),
  macSet: (on) => app.setLoginItemSettings({ openAtLogin: on }),
  ...fileLoginDeps(process.env),
};
let tray: Tray | undefined;

// One write at a time, each of the latest prefs.
let prefsWrite: Promise<void> = Promise.resolve();
function savePrefs(change: Partial<BackgroundPrefs>): Promise<void> {
  prefs = { ...prefs, ...change };
  const next = prefs;
  prefsWrite = prefsWrite
    .then(() => writePrefs(join(app.getPath("userData"), PREFS_FILE), next))
    .catch((e) => console.error(`mads: couldn't save ${PREFS_FILE}: ${e instanceof Error ? e.message : String(e)}`));
  return prefsWrite;
}

async function backgroundState(): Promise<BackgroundState> {
  return {
    startOnLogin: await getLoginState(loginKind, loginDeps),
    quitToTray: quitToTrayOn(prefs),
    trayPlace: trayPlace(process.platform),
  };
}

/** Start on login's default (once), or an autostart entry pointed back at a moved AppImage. */
async function reconcileLoginAtStart(): Promise<void> {
  try {
    const did = await reconcileLogin(loginKind, prefs, loginDeps);
    if (did === "applied-default") {
      await savePrefs({ loginDefaultApplied: true });
      console.log("mads: start on login is on (the default; Settings › General turns it off)");
    } else if (did === "repaired") {
      console.log("mads: the start-on-login entry now runs this app");
    }
  } catch (e) {
    // Not marked applied: the next launch tries again.
    console.error(`mads: couldn't set start on login: ${e instanceof Error ? e.message : String(e)}`);
  }
}

function trayImage(): Electron.NativeImage {
  if (process.platform === "darwin") {
    // A "Template" image: macOS draws it in the menu bar's own color (with @2x).
    return nativeImage.createFromPath(join(__dirname, "..", "assets", "icon", "trayTemplate.png"));
  }
  return nativeImage.createFromPath(ICON_PNG).resize({ width: 32, height: 32 });
}

/** The tray icon exists exactly while Quit to tray is on. */
function syncTray(): void {
  if (!quitToTrayOn(prefs)) {
    tray?.destroy();
    tray = undefined;
    return;
  }
  if (tray) return;
  tray = new Tray(trayImage());
  tray.setToolTip("mads");
  tray.setContextMenu(
    Menu.buildFromTemplate([
      { label: "Open mads", click: () => focusExistingWindow() },
      { type: "separator" },
      // The same quit as ⌘Q: the QuitGuard asks about busy shells, then the services stop.
      { label: "Quit mads", click: () => app.quit() },
    ]),
  );
  // Where a click on the icon itself is reported (Windows, some Linux trays), it opens the window.
  tray.on("click", () => focusExistingWindow());
}

/**
 * macOS: under Quit to tray the Dock icon shows while a window is open and
 * goes when the last one closes. Through the activation policy, not
 * dock.hide/show: a hide while a show is still settling (an app not yet
 * frontmost) is silently dropped, and the icon stays.
 */
function setInDock(on: boolean): void {
  if (process.platform === "darwin") app.setActivationPolicy(on ? "regular" : "accessory");
}

/** The first time the window closes into the tray, say where mads went. */
function showTrayNoticeOnce(): void {
  if (prefs.trayNoticeShown || !Notification.isSupported()) return;
  void savePrefs({ trayNoticeShown: true });
  new Notification(trayNotice(process.platform)).show();
}

function registerBackgroundHandlers(): void {
  ipcMain.handle("background:get", async (event) => (fromAppPage(event) ? backgroundState() : null));
  ipcMain.handle("background:set-start-on-login", async (event, on: unknown) => {
    if (!fromAppPage(event) || typeof on !== "boolean") return null;
    await setLogin(loginKind, on, loginDeps); // rejects in a dev run: the row is disabled there anyway
    await savePrefs({ loginDefaultApplied: true });
    return backgroundState();
  });
  ipcMain.handle("background:set-quit-to-tray", async (event, on: unknown) => {
    if (!fromAppPage(event) || typeof on !== "boolean") return null;
    await savePrefs({ quitToTray: on });
    syncTray();
    return backgroundState();
  });
}

// Set by app:relaunch; started once the quit is certain and the services are
// stopped (a quit the QuitGuard cancels never gets as far as will-quit).
let pendingRelaunch: RelaunchPlan | undefined;
function startPendingRelaunch(): void {
  if (!pendingRelaunch) return;
  const plan = pendingRelaunch;
  pendingRelaunch = undefined;
  startRelaunch(plan, undefined, (m) => console.error(`mads: ${m}`));
}
let servicesStopping = false;

// How long the relaunch helper waits for the new app's ready file before it
// puts the previous AppImage back.
const READY_WATCH_SECS = 30;

/**
 * The relaunch that ends an update: for an AppImage, the helper stays alive as
 * a watchdog and restores `<app>.previous` if the new app never reports ready
 * (relaunchWatch.ts). A mac bundle's helper moves `<bundle>.previous` back; a
 * deb's reinstalls the previous .deb when one is staged, else says what
 * happened (relaunchWatchPlatforms.ts).
 */
async function relaunchAfterUpdate(stagedVersion: string): Promise<void> {
  const common = {
    app: appIdentity,
    pid: process.pid,
    // Never --background: the watchdog waits for the new app's window to
    // report ready (shell-ready.json), and rolls the update back without it.
    argv: relaunchArgs(process.argv.slice(1)),
    env: process.env,
    resourcesPath: process.resourcesPath,
    shell: existsSync("/bin/bash") ? "/bin/bash" : "/bin/sh",
  };
  let plan: RelaunchPlan | null = null;
  if (appIdentity.kind === "appimage" && appIdentity.path) {
    const appPath = await fsp.realpath(appIdentity.path).catch(() => appIdentity.path);
    plan = planWatchedRelaunch({
      ...common,
      watch: {
        readyFile: shellReadyPath(madsHome()),
        expectVersion: normalizeVersion(stagedVersion),
        appPath,
        logFile: relaunchLogPath(madsHome()),
        timeoutSecs: READY_WATCH_SECS,
      },
    });
  }
  const watched = {
    readyFile: shellReadyPath(madsHome()),
    expectVersion: normalizeVersion(stagedVersion),
    logFile: relaunchLogPath(madsHome()),
    timeoutSecs: READY_WATCH_SECS,
    markerFile: updateFailurePath(madsHome()),
  };
  if (appIdentity.kind === "deb") {
    // The previous package, when the running version's .deb is still staged: the
    // watchdog reinstalls it through the root helper (asking again) if the new
    // app doesn't come up.
    const prev = pickPreviousDeb(await listStagedApps(madsHome()), appIdentity.version);
    plan = planWatchedDebRelaunch({
      ...common,
      ...watched,
      execPath: process.execPath,
      previous: prev && { path: prev.path, sha256: prev.sha256, version: prev.version },
      helperPath: debHelperTrusted() ? DEB_HELPER_PATH : "",
    });
  } else if (appIdentity.kind === "mac" && appIdentity.path) {
    plan = planWatchedMacRelaunch({ ...common, ...watched, bundle: appIdentity.path });
  }
  plan ??= planRelaunch({ ...common, execPath: process.execPath });
  if (plan) pendingRelaunch = plan;
  else app.relaunch({ args: common.argv });
  // Not app.quit(): a dock terminal with a running command would make the
  // QuitGuard ask, and on an unattended host (a remote update) nobody answers
  // while the services are already switched. The countdown warned about it.
  await quitGuard.quitUnattended();
}

// Watches `mads up` for a finished switch; with an app update staged for this
// shell it puts the file in place and relaunches once, after the switch's
// event is in the log (updateFlow.ts). The countdown and its deadline are
// `mads up`'s; this only acts on "done".
function startUpdateCoordinator(): void {
  if (appIdentity.kind === "none" || !servicesDir() || process.env.MADS_APP_NO_SERVICES === "1") return;
  const upJson = join(madsHome(), "run", "up.json");
  const coordinator = new UpdateCoordinator({
    app: appIdentity,
    readState: async () => parseUpState(await fsp.readFile(upJson, "utf8").catch(() => "")),
    staged: newestStaged,
    installed: (s) => stagedInstalled(appIdentity, s, diskProbes),
    writable: () => appWritable(appIdentity, diskProbes),
    install: installStagedNow,
    relaunch: (s) => relaunchAfterUpdate(s.version),
    log: (m) => console.log(`mads: ${m}`),
  });
  void coordinator.start();
  app.on("will-quit", () => coordinator.stop());
}

// Tells the relaunch helper's watchdog the new app is up: its window has
// loaded the app (not the services-stopped page).
let readyWritten = false;
function reportReady(wc: WebContents): void {
  if (readyWritten || appIdentity.kind === "none" || onServicesPage(wc)) return;
  readyWritten = true;
  void writeShellReady(madsHome(), app.getVersion(), process.pid);
  // An update whose app didn't come up (the watchdog's marker): this older app
  // is running instead; say so once.
  void takeUpdateFailureNotice(madsHome(), app.getVersion()).then((message) => {
    if (!message) return;
    const win = BrowserWindow.fromWebContents(wc);
    const options: Electron.MessageBoxOptions = { type: "warning", message: "The app update didn't start", detail: message, buttons: ["OK"] };
    void (win ? dialog.showMessageBox(win, options) : dialog.showMessageBox(options));
  });
}

// Where the bundled services are: the app's resources. MADS_SERVICES_DIR points
// an unpackaged run at a services tree of its own (the shell tests use a fake
// `mads`); a packaged app ignores it.
function servicesDir(): string | undefined {
  if (app.isPackaged) return join(process.resourcesPath, "services");
  return process.env.MADS_SERVICES_DIR || undefined;
}

function bootstrapNow(dir: string) {
  return bootstrapServices(dir, process.env, (m) => console.log(`mads: ${m}`), appEnvVars(appIdentity));
}

async function startServices(): Promise<void> {
  const dir = servicesDir();
  if (!dir || process.env.MADS_APP_NO_SERVICES === "1") return;
  try {
    const up = await bootstrapNow(dir);
    ROUTER_BASE_URL = up.url;
    supervisor.attach(up);
  } catch (e) {
    const reason = e instanceof Error ? e.message : String(e);
    console.error(`mads: services did not start: ${reason}`);
    showStartupError(reason);
    throw e;
  }
}

// The "Start mads again" button. The window's page, the Router's address and
// the bearer filter were all set up for the first address, so a restart that
// comes back somewhere else is refused rather than half-followed.
async function restartServices() {
  const up = await bootstrapNow(servicesDir()!);
  if (up.url !== ROUTER_BASE_URL) {
    await stopUp(up.child);
    throw new Error(`the services came back at ${up.url}, not ${ROUTER_BASE_URL}; quit mads and open it again`);
  }
  return up;
}

function dataUrl(html: string): string {
  return `data:text/html;charset=utf-8,${encodeURIComponent(html)}`;
}

// The stopped / starting page goes in the app's own window(s), replacing the
// page whose Router is gone.
function showServicesPage(html: string): void {
  for (const win of BrowserWindow.getAllWindows()) void win.loadURL(dataUrl(html));
}

/** Whether a window is showing the stopped page, the only place the restart button is honoured. */
function onServicesPage(wc: WebContents): boolean {
  return wc.getURL().startsWith("data:text/html");
}

function showStartupError(reason: string): void {
  setInDock(true); // a hidden start-at-login still shows why the services didn't start
  // Plain window: no preload, no router access, nothing but the text.
  const win = new BrowserWindow({ width: 720, height: 420, backgroundColor: "#1A1713", icon: ICON_PNG, autoHideMenuBar: true });
  void win.loadURL(dataUrl(errorPageHtml(reason, join(madsHome(), "logs"))));
}

// After the QuitGuard flow has let the quit through: end `mads up`, which
// stops the services it started, and wait for it briefly.
function stopServicesOnQuit(): void {
  app.on("will-quit", (event) => {
    supervisor.beginQuit(); // its exit from here on is ours, not news
    // Nothing to wait for when there is no child or it is already gone (it died
    // before this quit). Holding the quit for it anyway made the main process
    // need a second SIGTERM: stopUp resolved at once, so app.quit() ran inside
    // this very event, before Electron had cleared its "already quitting" flag,
    // and was ignored.
    if (servicesStopping || !supervisor.needsStop()) {
      startPendingRelaunch();
      return;
    }
    const up = supervisor.handle!;
    event.preventDefault();
    servicesStopping = true;
    void stopUp(up.child).finally(() => {
      startPendingRelaunch(); // the helper waits for this process to exit, then starts the app
      setImmediate(() => app.quit());
    });
  });
}

function createWindow(): void {
  setInDock(true); // back in the Dock while a window is open
  const win = new BrowserWindow({
    width: 1280,
    height: 800,
    backgroundColor: "#1A1713",
    icon: ICON_PNG, // ignored on macOS, where the bundle (or the Dock) owns it
    // The menu bar itself is chrome we don't want visible; Alt still reveals
    // it as an escape hatch. macOS has no equivalent bar to hide.
    autoHideMenuBar: process.platform !== "darwin",
    webPreferences: {
      preload: join(__dirname, "preload.js"),
      contextIsolation: true,
      nodeIntegration: false,
    },
  });

  // Links that open a new window (target="_blank" — e.g. preflight's
  // vendor install guides) belong in the user's browser, never in a child
  // BrowserWindow of the app. The app's own origin never goes there: a
  // relative href the browser resolved against it (a file link in agent
  // text, Cmd-clicked) would only open the Router in a browser tab. Markdown
  // links don't come through here at all (linkOpener.ts).
  const appUrl = DEV_SERVER_URL ?? ROUTER_BASE_URL;
  watchWindowActivity(win, refreshWindowActivity);
  // A reload or navigation drops the page's own report of what's open.
  win.webContents.on("did-start-loading", () => presence.setFocus(null));

  win.webContents.setWindowOpenHandler(({ url }) => {
    if (classifyNavigation(url, appUrl) === "external") void shell.openExternal(url);
    return { action: "deny" };
  });

  // The window never navigates: it has no back button, and nothing in the
  // app moves between pages. A reload is the exception, and it does pass
  // through will-navigate (the target is the current URL; Electron 44
  // reports window.location.reload() that way), so it is let through —
  // cancelling it left the "Updated — reloading" banner up forever.
  // Markdown links are opened by linkOpener.ts and never get here; this is
  // the backstop for anything else — off-origin http(s) goes to the browser,
  // the rest goes nowhere. will-redirect still lets a same-origin redirect
  // through, since the app's own first load may take one.
  win.webContents.on("will-navigate", (event, url) => {
    // The stopped page's button (services.ts stoppedPageHtml); nothing else is let near it.
    if (url === RESTART_HREF) {
      event.preventDefault();
      if (onServicesPage(win.webContents)) void supervisor.restart();
      return;
    }
    if (isReload(url, win.webContents.getURL(), appUrl)) return;
    event.preventDefault();
    if (classifyNavigation(url, appUrl) === "external") void shell.openExternal(url);
  });
  win.webContents.on("will-redirect", (event, url) => {
    const verdict = classifyNavigation(url, appUrl);
    if (verdict === "allow") return;
    event.preventDefault();
    if (verdict === "external") void shell.openExternal(url);
  });

  win.webContents.on("did-finish-load", () => reportReady(win.webContents));

  // The Router serves the built UI same-origin (scripts/app.sh guarantees
  // it's already up before Electron launches), so this is always an http(s)
  // origin — never file://, which would send Origin: null and fail the
  // Router's localhost-only CORS policy. The bearer hook is in place before
  // this, so the very first API call carries the token.
  // A window opened while the services are down (macOS, from the Dock) shows
  // the page that says so, not a Router that isn't there.
  if (supervisor.down) {
    void win.loadURL(
      dataUrl(supervisor.phase === "restarting" ? startingPageHtml() : stoppedPageHtml(supervisor.reason, join(madsHome(), "logs"))),
    );
  } else {
    void win.loadURL(appUrl);
  }
}

let started = false;

// Presence and notifications (docs/NOTIFICATIONS-DESIGN.md): main reports what
// this device is doing to the Router, and shows what the Router's notify
// stream says as OS notifications. Both read ROUTER_BASE_URL and the token
// lazily, so they're safe to build before startServices settles them.
const presence = new PresenceReporter({
  routerUrl: () => ROUTER_BASE_URL,
  token: () => currentToken,
  fetch: (input, init) => fetch(input, init),
  idleSeconds: () => powerMonitor.getSystemIdleTime(),
  log: (message) => console.warn(`mads: ${message}`),
});

const sessionOpener = new SessionOpener({
  window: () => {
    const wc = BrowserWindow.getAllWindows()[0]?.webContents;
    return wc ? { isLoading: () => wc.isLoading(), send: (channel, ...args) => wc.send(channel, ...args) } : undefined;
  },
  focusWindow: () => focusExistingWindow(),
});

const notifications = new NotificationController({
  routerUrl: () => ROUTER_BASE_URL,
  token: () => currentToken,
  fetch: (input, init) => fetch(input, init),
  isSupported: () => Notification.isSupported(),
  create: (options) => new Notification(options),
  openSession: (id) => sessionOpener.open(id),
  enabled: () => presence.notificationsEnabled,
  log: (message) => console.warn(`mads: ${message}`),
});

// A window counts for presence only while focused, showing and not minimized.
function refreshWindowActivity(): void {
  presence.setWindowActive(
    BrowserWindow.getAllWindows().some((w) => !w.isDestroyed() && windowIsActive(w)),
  );
}

function startPresenceAndNotifications(): void {
  // Diagnostic: on Linux Wayland these may not work (docs/NOTIFICATIONS-DESIGN.md, Open).
  console.log(
    `mads: system idle ${powerMonitor.getSystemIdleTime()}s, state ${powerMonitor.getSystemIdleState(60)}`,
  );
  const away = () => presence.setSuspended(true);
  const back = () => presence.setSuspended(false);
  powerMonitor.on("suspend", away);
  powerMonitor.on("lock-screen", away);
  powerMonitor.on("shutdown", away);
  powerMonitor.on("resume", back);
  powerMonitor.on("unlock-screen", back);
  app.on("before-quit", () => void presence.sendOff());
  presence.start();
  notifications.start();
}

/** Brings the running app's window forward (a second launch), reopening one on macOS if none is left. */
function focusExistingWindow(): void {
  const win = BrowserWindow.getAllWindows()[0];
  if (!win) {
    if (!started) return;
    createWindow();
    // From the tray or a second launch, both the user asking: macOS would
    // otherwise open it behind the app they were in.
    if (process.platform === "darwin") app.focus({ steal: true });
    return;
  }
  if (win.isMinimized()) win.restore();
  win.show();
  win.focus();
}

app.whenReady().then(async () => {
  if (!holdsLock) return;
  if (process.execPath.includes("/Electron.app/")) app.dock?.setIcon(ICON_PNG);
  prefs = await readPrefs(join(app.getPath("userData"), PREFS_FILE));
  // Started by the login entry with Quit to tray on: no window, no Dock icon, just the tray.
  const hidden = startsHidden({
    argv: process.argv,
    wasOpenedAtLogin: loginKind.kind === "mac" && app.getLoginItemSettings().wasOpenedAtLogin,
    quitToTray: quitToTrayOn(prefs),
  });
  if (hidden) setInDock(false);
  syncTray();
  void reconcileLoginAtStart();
  stopServicesOnQuit();
  // Before anything reads ROUTER_BASE_URL. On failure the error window is
  // already up and the app stays open on it.
  try {
    await startServices();
  } catch {
    return;
  }
  started = true;
  registerAppHandlers();
  registerAppUpdateHandlers();
  startUpdateCoordinator();
  registerBackgroundHandlers();
  loadToken();
  followTokenRotation();
  injectRouterBearer();
  if (!hidden) createWindow();
  startPresenceAndNotifications();
});

// Not emitted for a quit (app.quit closes the windows itself), only when the
// user closes the last one. Closed, not hidden: the renderer's memory goes
// with it, and the dock shells keep running in the shell host.
app.on("window-all-closed", () => {
  const next = onLastWindowClosed(process.platform, quitToTrayOn(prefs));
  if (next === "quit") {
    app.quit();
  } else if (next === "tray") {
    setInDock(false);
    showTrayNoticeOnce();
  }
});

app.on("activate", () => {
  if (started && BrowserWindow.getAllWindows().length === 0) {
    createWindow();
  }
});
