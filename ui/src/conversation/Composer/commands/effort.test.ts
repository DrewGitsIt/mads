import { describe, expect, it, vi } from "vitest";
import { FakeRouterClient } from "../../../router/fixtures";
import type { Session } from "../../../router/types";
import { effortCommand } from "./effort";
import { modelCommand } from "./model";
import { availability } from "./registry";
import type { CommandApi, CommandContext } from "./types";

const session = { id: "s1", model: "claude-sonnet-5" } as Session;
const ctxOf = (over: Partial<CommandContext> = {}, effort?: string): CommandContext => ({
  routerClient: new FakeRouterClient(),
  sessionId: "s1",
  provider: "claude-code",
  session: { ...session, effort },
  effort: {
    supported: true,
    efforts: [{ id: "low" }, { id: "high", description: "Thinks longer" }, { id: "xhigh" }],
    defaultEffort: "medium",
  },
  ...over,
});

function apiOf(ctx: CommandContext, result: unknown = false) {
  const updateSession = vi.fn().mockResolvedValue(result);
  const notify = vi.fn();
  const fail = vi.fn();
  return { api: { ctx, updateSession, notify, fail } as unknown as CommandApi, updateSession, notify, fail };
}

describe("/effort", () => {
  it("is available when the harness and model take levels", () => {
    expect(availability(effortCommand, ctxOf())).toEqual({ ok: true });
  });

  it("is unavailable with a reason when the harness has no effort support", () => {
    expect(availability(effortCommand, ctxOf({ effort: { supported: false, efforts: [] } }))).toEqual({
      ok: false,
      reason: "Claude Code doesn't support effort levels",
    });
  });

  it("is unavailable with a reason when the model lists no levels", () => {
    expect(availability(effortCommand, ctxOf({ effort: { supported: true, efforts: [] } }))).toEqual({
      ok: false,
      reason: "claude-sonnet-5 has no effort levels",
    });
  });

  it("names the model by its display name when the catalog has one", () => {
    expect(
      availability(effortCommand, ctxOf({ effort: { supported: true, efforts: [], modelName: "Sonnet 5" } })),
    ).toEqual({ ok: false, reason: "Sonnet 5 has no effort levels" });
  });

  it("is unavailable without a provider", () => {
    expect(availability(effortCommand, ctxOf({ provider: undefined }))).toEqual({
      ok: false,
      reason: "This session has no provider yet",
    });
  });

  it("lists Default (the harness's) then the native levels, marking the current one", async () => {
    const opts = await effortCommand.options!(ctxOf({}, "high"));
    expect(opts.map((o) => o.label)).toEqual(["Default (medium)", "low", "high", "xhigh"]);
    expect(opts.find((o) => o.id === "high")?.detail).toBe("Current · Thinks longer");
    expect(opts[0].detail).toBe("The harness's own default");

    const unset = await effortCommand.options!(ctxOf());
    expect(unset[0].detail).toBe("Current · The harness's own default");
    expect(unset.find((o) => o.id === "low")?.detail).toBeUndefined();
  });

  it("labels the Default row plainly when the harness reports no default", async () => {
    const opts = await effortCommand.options!(ctxOf({ effort: { supported: true, efforts: [{ id: "max" }] } }));
    expect(opts[0].label).toBe("Default");
  });

  it("sets a typed level by its native name", async () => {
    const ctx = ctxOf();
    const { api, updateSession, notify } = apiOf(ctx);
    await effortCommand.execute({ args: "high" }, api);
    expect(updateSession).toHaveBeenCalledWith({ effort: "high" });
    expect(notify).toHaveBeenCalledWith("Effort set to high");
  });

  it("clears back to the harness default with the Default row or a typed 'default'", async () => {
    const ctx = ctxOf({}, "high");
    const { api, updateSession, notify } = apiOf(ctx);
    await effortCommand.execute({ args: "default" }, api);
    expect(updateSession).toHaveBeenCalledWith({ effort: "" });
    expect(notify).toHaveBeenCalledWith("Effort reset to default (medium)");
  });

  it("sets a harness level literally named 'default' rather than clearing", async () => {
    const ctx = ctxOf({ effort: { supported: true, efforts: [{ id: "default" }, { id: "low" }] } }, "low");
    const { api, updateSession, notify } = apiOf(ctx);
    await effortCommand.execute({ args: "default" }, api);
    expect(updateSession).toHaveBeenCalledWith({ effort: "default" });
    expect(notify).toHaveBeenCalledWith("Effort set to default");
  });

  it("says when the change waits for the current turn", async () => {
    const { api, notify } = apiOf(ctxOf(), true);
    await effortCommand.execute({ args: "xhigh" }, api);
    expect(notify).toHaveBeenCalledWith("Effort set to xhigh — applies when the current turn finishes.");
  });

  it("refuses a level the model doesn't list", async () => {
    const { api, updateSession, fail } = apiOf(ctxOf());
    await effortCommand.execute({ args: "ultra" }, api);
    expect(updateSession).not.toHaveBeenCalled();
    expect(fail).toHaveBeenCalledWith('No effort level named "ultra".');
  });

  it("surfaces the Router's error", async () => {
    const { api, updateSession, fail } = apiOf(ctxOf());
    updateSession.mockRejectedValue(new Error("saved, but the agent couldn't take it"));
    await effortCommand.execute({ args: "low" }, api);
    expect(fail).toHaveBeenCalledWith("saved, but the agent couldn't take it");
  });
});

describe("/model clearing the effort", () => {
  it("appends the Router's effort reset to the confirmation", async () => {
    const ctx = ctxOf();
    const client = ctx.routerClient as FakeRouterClient;
    vi.spyOn(client, "listModels").mockResolvedValue([{ id: "claude-haiku-5", name: "Claude Haiku 5" }]);
    const note = "Effort reset to default — claude-haiku-5 doesn't take xhigh.";
    const { api, notify } = apiOf(ctx, { queued: false, note });
    await modelCommand.execute({ args: "claude-haiku-5" }, api);
    expect(notify).toHaveBeenCalledWith(`Model set to Claude Haiku 5. ${note}`);
  });

  it("keeps the queued wording before the note", async () => {
    const ctx = ctxOf();
    vi.spyOn(ctx.routerClient as FakeRouterClient, "listModels").mockResolvedValue([
      { id: "claude-haiku-5", name: "Claude Haiku 5" },
    ]);
    const { api, notify } = apiOf(ctx, { queued: true, note: "Effort reset to default — claude-haiku-5 doesn't take xhigh." });
    await modelCommand.execute({ args: "claude-haiku-5" }, api);
    expect(notify).toHaveBeenCalledWith(
      "Model set to Claude Haiku 5 — applies when the current turn finishes. Effort reset to default — claude-haiku-5 doesn't take xhigh.",
    );
  });
});
