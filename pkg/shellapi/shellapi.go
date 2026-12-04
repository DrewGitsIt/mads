// Package shellapi is the contract between the Electron shell (window,
// terminals, the window.mads bridge, token injection, service bootstrap) and
// the UI the Router serves (docs/RELEASES-DESIGN.md, decision 22).
//
// Required is the shell API this build of the services needs. The Router
// reports it on GET /version; the release manifest carries it as
// `shell_api` (tools/release reads this constant), so the Update Service can
// tell, before a switch, whether the running app is too old for the release.
// The shell reports the value it implements as ui/electron/shellApi.ts's
// SHELL_API. Raise Required only when the UI starts depending on something a
// shell older than that doesn't do.
package shellapi

// Required is the lowest shell API these services work with.
const Required = 1

// Legacy is the shell API of an app from before the shell reported one
// (v0.1.0-rc.3 and earlier): the original contract.
const Legacy = 1
