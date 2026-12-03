/**
 * Where a URL the app window was asked to go to belongs: "allow" for the
 * app's own origin, "external" for any other http(s) URL (the user's
 * browser), "block" for anything else — mailto:, file:, javascript:, an
 * unparsable string. main.ts decides what each verdict means per event:
 * will-navigate keeps the window put even for "allow" (it has no back
 * button) except for a reload (isReload), will-redirect lets a same-origin
 * redirect through.
 */
export type NavigationVerdict = "allow" | "external" | "block";

export function classifyNavigation(url: string, appUrl: string): NavigationVerdict {
  let target: URL;
  try {
    target = new URL(url);
  } catch {
    return "block";
  }
  if (target.origin === new URL(appUrl).origin) return "allow";
  return target.protocol === "http:" || target.protocol === "https:" ? "external" : "block";
}

/**
 * Whether a will-navigate is the page reloading itself. Electron reports a
 * renderer-initiated reload (window.location.reload(), location.assign of
 * the current URL) through will-navigate with the current URL as its target,
 * so a handler that cancels every will-navigate silently breaks reloading
 * (measured on Electron 44). The same-URL, same-origin pair is the whole
 * test: anything that goes somewhere else is still not a reload.
 */
export function isReload(url: string, currentUrl: string, appUrl: string): boolean {
  if (!currentUrl || url !== currentUrl) return false;
  return classifyNavigation(url, appUrl) === "allow";
}
