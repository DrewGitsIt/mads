import { providerLabel } from "../../../features/settings/providerBehaviors";
import { confirmation, pickOption } from "./pickOption";
import { updateOutcome } from "./types";
import type { CommandContext, CommandDescriptor, CommandOption } from "./types";

/**
 * The "Default" row's id: picking it clears the session's level (POST effort
 * ""). Not a word a harness could use as a level — claude-agent-acp really
 * has a level named "default" — so the two never collide; typed
 * "/effort default" is resolved in execute (the harness's own "default"
 * level when the model has one, else this row).
 */
export const DEFAULT_EFFORT_OPTION = "mads:default";

/** What typing "/effort default" means when no level of that name exists. */
const DEFAULT_WORD = "default";

/** "Default (medium)" when the harness reports its default, else "Default". */
export function defaultEffortLabel(defaultEffort: string | undefined): string {
  return defaultEffort ? `Default (${defaultEffort})` : "Default";
}

/** The current model's levels (native names, lowest first) and a "Default" row that clears back to the harness's own. */
export function effortOptions(ctx: CommandContext): CommandOption[] {
  const support = ctx.effort;
  if (!support?.supported) return [];
  const current = ctx.session?.effort;
  const mark = (on: boolean, detail?: string) =>
    on ? (detail ? `Current · ${detail}` : "Current") : detail;
  return [
    {
      id: DEFAULT_EFFORT_OPTION,
      label: defaultEffortLabel(support.defaultEffort),
      detail: mark(!current, "The harness's own default"),
    },
    ...support.efforts.map((e) => ({
      id: e.id,
      label: e.id,
      detail: mark(e.id === current, e.description),
    })),
  ];
}

/**
 * /effort ‹level› — sets this session's reasoning-effort level, in the
 * harness's native vocabulary, persisted on the session like the model.
 * Never emulated: a harness without effort support (or a model listing no
 * levels) leaves the command disabled with the reason, like /compact.
 */
export const effortCommand: CommandDescriptor = {
  name: "effort",
  description: "Set this session's reasoning effort",
  available: (ctx) => {
    const harness = ctx.provider ? providerLabel(ctx.provider) : "This harness";
    if (!ctx.provider) return { ok: false, reason: "This session has no provider yet" };
    if (ctx.effort && !ctx.effort.supported) return { ok: false, reason: `${harness} doesn't support effort levels` };
    if (!ctx.effort || ctx.effort.efforts.length === 0) {
      const model = ctx.effort?.modelName || ctx.session?.model;
      return { ok: false, reason: `${model ? model : "This model"} has no effort levels` };
    }
    return { ok: true };
  },
  options: async (ctx) => effortOptions(ctx),
  execute: async (invocation, api) => {
    try {
      // Typed "default": the harness's own level of that name wins when the
      // model has one (pickOption would also match the "Default" row's label).
      const typed = invocation.args.trim().toLowerCase();
      const options = effortOptions(api.ctx);
      const option =
        !invocation.option && typed === DEFAULT_WORD
          ? (options.find((o) => o.id.toLowerCase() === DEFAULT_WORD) ??
            options.find((o) => o.id === DEFAULT_EFFORT_OPTION))
          : await pickOption(effortCommand, invocation, api.ctx);
      if (!option) {
        api.fail(`No effort level named "${invocation.args.trim()}".`);
        return;
      }
      const clearing = option.id === DEFAULT_EFFORT_OPTION;
      const { queued, note } = updateOutcome(await api.updateSession({ effort: clearing ? "" : option.id }));
      const what = clearing
        ? `Effort reset to ${option.label.replace(/^Default/, "default")}`
        : `Effort set to ${option.id}`;
      api.notify(confirmation(what, queued, note));
    } catch (err) {
      api.fail(err instanceof Error ? err.message : String(err));
    }
  },
};
