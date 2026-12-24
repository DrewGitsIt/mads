import { useMemo } from "react";
import { useProviderInfos } from "./useProviderInfos";
import { useProviderModels } from "./useProviderModels";
import type { Model, ModelEffort, ProviderInfo, ProviderSupport } from "./types";

/**
 * What a session's harness and model can do about reasoning effort: the
 * provider matrix's `effort` row (providers/provider/matrix.go) plus the
 * current model's own levels (GET /providers/{name}/models' `efforts`).
 * Levels keep the harness's native names — never mapped onto a shared
 * scale — and effort is never emulated: without support /effort is
 * unavailable and the dock shows no effort segment.
 */
export interface EffortSupport {
  /** The provider takes an effort level at all. */
  supported: boolean;
  /** The current model's levels, lowest first; empty when it lists none (or models are still loading). */
  efforts: ModelEffort[];
  /** The level the harness uses with none set, when it reports one. */
  defaultEffort?: string;
  /** The current model's display name, when the catalog lists it (callers fall back to the id). */
  modelName?: string;
}

const works = (s: ProviderSupport | undefined) => s === "native" || s === "emulated";

/**
 * A provider + model's effort support. Like compactionSupport, an unknown
 * matrix (loading, failed fetch, an older Router) doesn't hide anything on
 * its own — but an older Router's models carry no `efforts`, so nothing
 * offers a level there either.
 */
export function effortSupport(
  infos: ProviderInfo[],
  models: Model[],
  provider: string | undefined,
  model: string | undefined,
): EffortSupport {
  const matrix = infos.find((p) => p.name === provider)?.matrix;
  const supported = Boolean(provider) && (matrix?.effort === undefined ? true : works(matrix.effort));
  if (!supported) return { supported: false, efforts: [] };
  const m = models.find((x) => x.id === model);
  return { supported, efforts: m?.efforts ?? [], defaultEffort: m?.default_effort, modelName: m?.name };
}

/**
 * effortSupport for one session, live from GET /providers and the model
 * catalog. Stable identity while the answer is unchanged — it goes into the
 * Composer's command context deps.
 */
export function useEffortSupport(provider: string | undefined, model: string | undefined): EffortSupport {
  const support = effortSupport(useProviderInfos(), useProviderModels()[provider ?? ""] ?? [], provider, model);
  const key = JSON.stringify(support);
  // eslint-disable-next-line react-hooks/exhaustive-deps -- keyed on the value
  return useMemo(() => support, [key]);
}
