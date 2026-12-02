import { useSyncExternalStore } from "react";

function applied(): "dark" | "light" {
  return document.documentElement.dataset.theme === "light" ? "light" : "dark";
}

// One observer for every caller: a rail of device sigils reads this per
// card, and each must not watch the root on its own.
const listeners = new Set<() => void>();
let observer: MutationObserver | null = null;

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (!observer) {
    observer = new MutationObserver(() => {
      for (const l of listeners) l();
    });
    observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      observer?.disconnect();
      observer = null;
    }
  };
}

/**
 * The theme applyTheme last put on the document root — "system" already
 * resolved — kept current as it changes, so a scoped preview can match it.
 */
export function useAppliedTheme(): "dark" | "light" {
  return useSyncExternalStore(subscribe, applied, applied);
}
