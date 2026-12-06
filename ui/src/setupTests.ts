import { afterEach, beforeEach } from "vitest";
import { cleanup, configure } from "@testing-library/react";
import { clearAllStagedAttachments } from "./components/Attachments/stagedAttachments";
import { clearAllDrafts } from "./conversation/Composer/composerDrafts";
import { clearLaunchpadDraft } from "./features/sessions/launchpad/launchpadDraft";

// waitFor / findBy* give up after 1 s by default. A render that takes 100 ms
// alone takes seconds when the suite's workers share a busy (or small) CPU,
// so a 1 s ceiling fails tests that are right. It is only a ceiling: a passing
// wait returns as soon as it holds, and a wait that should fail still does.
configure({ asyncUtilTimeout: 5000 });

// Node >= 25 defines global localStorage/sessionStorage accessors that
// return undefined unless --localstorage-file is passed, and — because
// happy-dom's window IS globalThis under vitest — they shadow happy-dom's
// own Storage. Install an in-memory stand-in so tests behave the same on
// Node 22 (CI) and newer.
class MemoryStorage implements Storage {
  private store = new Map<string, string>();
  get length() {
    return this.store.size;
  }
  key(index: number) {
    return [...this.store.keys()][index] ?? null;
  }
  getItem(key: string) {
    return this.store.get(key) ?? null;
  }
  setItem(key: string, value: string) {
    this.store.set(key, String(value));
  }
  removeItem(key: string) {
    this.store.delete(key);
  }
  clear() {
    this.store.clear();
  }
}

for (const name of ["localStorage", "sessionStorage"] as const) {
  if (typeof globalThis[name] === "undefined") {
    Object.defineProperty(globalThis, name, {
      value: new MemoryStorage(),
      configurable: true,
      writable: true,
    });
  }
}

// The event bus keeps its cursor and readiness for the window's life, and
// reads the log head before its first connect. Each test gets a fresh bus
// primed at cursor 0 (ready, so a first subscribe opens at once with
// since=0); router/events.test.ts resets it to undefined to exercise the head
// read. Imported lazily for the same vi.mock reason as below.
beforeEach(async () => {
  (await import("./router/events")).resetEventsBusForTests?.(0);
});

afterEach(async () => {
  cleanup();
  // One in-memory store for the whole file: without this, state a test persisted
  // (the rail's seen-session ids, say) decides what the next test renders.
  localStorage.clear();
  // Same for staged composer attachments (which also hold the RouterClient
  // the first test to touch a session handed them) and the launchpad draft.
  clearAllStagedAttachments();
  clearLaunchpadDraft();
  // And each session's composer draft, which would pre-fill the next test's composer.
  clearAllDrafts();
  // And the window-wide session list, which otherwise hands one test's
  // sessions (and its in-flight fetch) to the next. Imported lazily: a module
  // a setup file imports up front is cached before the test file's vi.mock
  // calls register, so a static import here would pull router/events past
  // the tests that mock it.
  (await import("./router/sessionsStore")).resetSessionsStoreForTests?.();
  // And the window-wide repo state (COMMIT-LAND-PUSH D10), lazily for the same reason.
  (await import("./router/repoStateStore")).resetRepoStateStoreForTests?.();
  // And the window-wide change sets the rail and the Changes tab share.
  (await import("./files/useChangeSet")).resetChangeSetStoreForTests?.();
  // And the per-session worktree recounts (in flight, and when each last finished).
  (await import("./conversation/Worktree/worktreeRefresh")).resetWorktreeRefreshForTests?.();
  // And which git state parts each session has "updating" (docs/GIT-STATE-DESIGN.md).
  (await import("./router/gitUpdating")).resetGitUpdatingForTests?.();
  // And each session's in-memory Shell dock view state (open/height), which
  // outlives the localStorage cleared above and would open the next test's dock.
  (await import("./conversation/ShellDock/dockState")).resetShellDockCache?.();
});
