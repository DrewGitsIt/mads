import type { Model, Usage } from "./types";

// Unambiguous model identity for display: the discovered display name
// (already version-qualified server-side, e.g. "Claude Sonnet 5"), or the
// raw model ID if it isn't in the discovered list (retired/unknown model,
// or a provider whose Models() call failed). Never returns a bare family
// name — every caller that shows a model MUST go through this.
export function modelDisplayName(modelId: string | undefined, models: Model[]): string | undefined {
  if (!modelId) return undefined;
  return models.find((m) => m.id === modelId)?.name ?? modelId;
}

// Context-window size (tokens) for the dock's context rim, when the provider
// didn't report one (usage.context_window wins). No models-catalog endpoint
// carries this yet, so it's a pinned lookup keyed by id substring. Every
// current Claude model is 200k; unknown models fall back to that so the rim
// still reads approximately rather than hiding.
const DEFAULT_CONTEXT_WINDOW = 200_000;

// Per-id overrides go here as models with non-200k windows appear (e.g. a 1M
// beta). Empty today — every current Claude model is 200k.
const CONTEXT_WINDOWS: Record<string, number> = {};

export function contextWindowForModel(modelId: string | undefined): number {
  if (modelId && CONTEXT_WINDOWS[modelId]) return CONTEXT_WINDOWS[modelId];
  return DEFAULT_CONTEXT_WINDOW;
}

/** Whether a usage record counted any tokens: one that didn't is a turn that made no model call (claude-code's /compact), not a reading. */
export function countsTokens(usage: Usage): boolean {
  return (
    (usage.context_tokens ?? 0) +
      usage.input_tokens +
      (usage.cache_read_input_tokens ?? 0) +
      (usage.cache_creation_input_tokens ?? 0) >
    0
  );
}

export interface ContextOccupancy {
  unknown?: false;
  /** Prompt-side tokens the next request will carry. */
  used: number;
  window: number;
  /** used/window as a 0-100 integer, clamped. */
  pct: number;
}

/** A usage record that measured no occupancy: the meter says "unknown", never a guess. */
export interface UnknownOccupancy {
  unknown: true;
}

/**
 * Context occupancy for a turn's usage record: usage.context_tokens, the
 * prompt side of the turn's FINAL API call, which is what the next request
 * actually carries. Nothing else stands in for it. The summed token fields
 * are a billing aggregate — on claude-code every tool round-trip re-reads
 * the cached prefix, so they overstate occupancy by roughly the call count
 * (a turn that ended in an API error reported 5.9M against a 1M window) —
 * and hermes' input_tokens is the turn's increment. So a record without
 * context_tokens is unknown occupancy, shown as such.
 *
 * Shared so the places that show occupancy — the session dock's context rim
 * (and its + menu's context row) and the session rail's tooltip — cannot
 * disagree. Undefined when there is no usage at all, or no window to judge a
 * measured figure against.
 */
export function contextOccupancy(
  usage: Usage | undefined,
  fallbackWindow: number | undefined,
): ContextOccupancy | UnknownOccupancy | undefined {
  if (usage === undefined) return undefined;
  const used = usage.context_tokens ?? 0;
  if (used <= 0) return { unknown: true };
  const window = usage.context_window || fallbackWindow;
  if (window === undefined || window <= 0) return undefined;
  return { used, window, pct: Math.min(100, Math.round((used / window) * 100)) };
}
