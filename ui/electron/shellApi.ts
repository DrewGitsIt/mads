/**
 * The shell API this build of the Electron shell implements
 * (docs/RELEASES-DESIGN.md decision 22): the contract between the shell
 * (window, terminals, the window.mads bridge, token injection, service
 * bootstrap) and the UI the Router serves.
 *
 * The services say the lowest value they work with (GET /version's
 * `shell_api`, pkg/shellapi.Required in Go, also the release manifest's
 * `shell_api`). Raise this when the shell gains something a newer UI relies
 * on; raise pkg/shellapi.Required only when the UI stops working without it.
 */
// 2: window.mads.background (Settings › General: Start on login, Quit to tray).
export const SHELL_API = 2;
