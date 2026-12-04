/**
 * Whether this run should hold Electron's single-instance lock.
 *
 * The lock lives in the userData directory (a SingletonLock in it), so it
 * guards one data directory, not one "kind" of app. The packaged app and a
 * dev run (`npm --prefix ui start`, scripts/app.sh) share the pinned
 * "mads-ui" directory, so a lock taken by both would make whichever starts
 * second quit silently, a dev run because the installed app is open or the
 * other way round. So:
 *
 *   packaged                       lock (the app guarding itself)
 *   unpackaged, own MADS_USER_DATA_DIR   lock (the directory is private to that run)
 *   unpackaged, shared directory   no lock (as before; dev runs may stack)
 *
 * A packaged app started with MADS_USER_DATA_DIR locks that directory alone,
 * so it doesn't collide with the installed app's.
 */
export function wantsSingleInstanceLock(i: { packaged: boolean; userDataOverride: string | undefined }): boolean {
  return i.packaged || !!i.userDataOverride;
}
