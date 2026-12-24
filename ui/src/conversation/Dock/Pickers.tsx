import type { CSSProperties } from "react";
import { Caret } from "../../components/Caret/Caret";
import { Popover } from "../../components/Popover/Popover";
import { modelDisplayName } from "../../router/modelDisplay";
import type { Model, ModelEffort, ProviderBehavior, ProviderSupport, SessionTrust } from "../../router/types";
import { providerLabel } from "../../features/settings/providerBehaviors";
import { trustLabel, trustLevels } from "../../features/sessions/pills/trustLevels";
import { shortModel, shortPersona, trustTone } from "./dockLabels";
import styles from "./StatusLine.module.css";

/** Popover's default placement is below its anchor; the dock's pickers open upward. */
export const UPWARD_LEFT: CSSProperties = {
  top: "auto",
  bottom: "calc(100% + 6px)",
  left: 0,
  padding: 4,
  zIndex: "var(--z-dock-menu)",
};
export const UPWARD_RIGHT: CSSProperties = {
  top: "auto",
  bottom: "calc(100% + 6px)",
  left: "auto",
  right: 0,
  padding: 4,
  zIndex: "var(--z-dock-menu)",
};

export function cx(...names: (string | false | undefined)[]): string {
  return names.filter(Boolean).join(" ");
}

/**
 * Full text above ~700px, short below (container query on the dock), and
 * neither below ~520px when `iconOnly` — the icon carries the segment then.
 * One span when the short form is the same text.
 */
export function Ladder({ full, short, iconOnly }: { full: string; short: string; iconOnly?: boolean }) {
  if (full === short) {
    return <span className={cx(styles.text, iconOnly && styles.vNotMin)}>{full}</span>;
  }
  return (
    <>
      <span className={cx(styles.text, styles.vFull)}>{full}</span>
      <span className={cx(styles.text, styles.vMid, !iconOnly && styles.vMidKeep)}>{short}</span>
    </>
  );
}

interface SegmentPickerProps {
  open: boolean;
  onOpen: () => void;
  onClose: () => void;
}

/**
 * Persona: the persona's name (never an `agt_…` id), read-only. A persona's
 * prompt, tools and permissions are read once at spawn, so swapping one
 * mid-session would need a Router endpoint that bounces the child the way
 * trust does — until then the segment only says who is running.
 */
export function PersonaSegment({ label }: { label: string }) {
  return (
    <span
      className={cx(styles.seg, styles.segStatic)}
      aria-label={label}
      title={`Persona: ${label}`}
      data-segment="persona"
    >
      <span className={styles.avatar} aria-hidden="true">
        {(label.trim()[0] ?? "?").toUpperCase()}
      </span>
      <Ladder full={label} short={shortPersona(label)} iconOnly />
    </span>
  );
}

/**
 * Model: a dropdown of the session provider's own models — not a free-text
 * field. With no discovered models (provider Models() empty/failed), or no
 * `onSelect`, it is a static segment rather than an empty menu.
 */
export function ModelSegment({
  provider,
  model,
  models,
  open,
  onOpen,
  onClose,
  onSelect,
}: SegmentPickerProps & { provider?: string; model: string; models: Model[]; onSelect?: (id: string) => void }) {
  const label = modelDisplayName(model, models) ?? model;
  const title = `Model: ${model}${provider ? ` (${provider})` : ""}`;
  const face = (
    <>
      <span className={styles.dot} style={{ background: "var(--info)" }} aria-hidden="true" />
      <Ladder full={label} short={shortModel(label)} iconOnly />
    </>
  );

  if (models.length === 0 || !onSelect) {
    return (
      <span className={cx(styles.seg, styles.segStatic)} title={title} aria-label={label} data-segment="model">
        {face}
      </span>
    );
  }

  return (
    <Popover
      open={open}
      onClose={onClose}
      style={UPWARD_LEFT}
      anchor={
        <button
          type="button"
          className={styles.seg}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-label={label}
          title={title}
          data-segment="model"
          onClick={() => (open ? onClose() : onOpen())}
        >
          {face}
          <Caret />
        </button>
      }
    >
      <div className={styles.menu}>
        {provider && <div className={styles.menuHead}>{provider}</div>}
        <div role="listbox" aria-label="Model" className={styles.options}>
          {models.map((m) => (
            <button
              key={m.id}
              type="button"
              role="option"
              aria-selected={m.id === model}
              className={cx(styles.item, m.id === model && styles.itemSelected)}
              onClick={() => onSelect(m.id)}
            >
              {m.name}
            </button>
          ))}
        </div>
      </div>
    </Popover>
  );
}

/**
 * Trust: the session's live level, switched from an upward dropdown — the
 * affordance the blocked-permission banner's "raise trust" points at. An
 * unset trust renders as Limited, the backend's builtin default
 * (services/router/internal/api/sessiondefaults.go). Selecting a level
 * restarts the agent process (trust is spawn-time only in the runner).
 *
 * A level the provider can't run is never shown as if it were running: the
 * Router reports the fallback on the record (effective_trust), and the
 * segment reads "Trust: Auto-review → Limited" with the reason on hover. The
 * menu marks every level the provider doesn't natively support with ⚠ before
 * it's picked, from the provider's own matrix, with what happens instead on
 * hover.
 *
 * The value never collapses in a narrow dock; only the "Trust: " prefix
 * drops below ~700px. Without `onSelect` it is a static segment.
 */
export function TrustSegment({
  trust,
  effectiveTrust,
  provider,
  matrix,
  open,
  onOpen,
  onClose,
  onSelect,
}: SegmentPickerProps & {
  trust?: SessionTrust;
  effectiveTrust?: SessionTrust;
  provider?: string;
  matrix?: Record<ProviderBehavior, ProviderSupport>;
  onSelect?: (trust: SessionTrust) => void;
}) {
  const levels = trustLevels(matrix, provider ? providerLabel(provider) : undefined, provider);
  const current = trust ?? "limited";
  const fallback = effectiveTrust && effectiveTrust !== current ? effectiveTrust : undefined;
  const asked = trustLabel(current);
  const value = fallback ? `${asked} → ${trustLabel(fallback)}` : asked;
  const label = `Trust: ${value}`;
  const reason = fallback
    ? `${provider ?? "This provider"} doesn't support ${asked.toLowerCase()}; running as ${trustLabel(fallback)}`
    : undefined;
  const face = (
    <>
      <span
        className={styles.dot}
        style={{ background: `var(--${trustTone(fallback ?? current)})` }}
        aria-hidden="true"
      />
      {/* No trailing space: the segment's flex gap is the one space. */}
      <span className={cx(styles.text, styles.vFull)}>Trust:</span>
      <span className={styles.text}>{value}</span>
    </>
  );

  if (!onSelect) {
    return (
      <span
        className={cx(styles.seg, styles.segStatic, styles.trust)}
        title={reason}
        aria-label={label}
        data-segment="trust"
      >
        {face}
      </span>
    );
  }

  return (
    <Popover
      open={open}
      onClose={onClose}
      style={UPWARD_LEFT}
      anchor={
        <button
          type="button"
          className={cx(styles.seg, styles.trust)}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-label={label}
          title={reason ?? "Trust level — changing it restarts the agent"}
          data-segment="trust"
          onClick={() => (open ? onClose() : onOpen())}
        >
          {face}
          <Caret />
        </button>
      }
    >
      <div className={styles.menu}>
        <div className={styles.menuHead}>Trust</div>
        <div role="listbox" aria-label="Trust level" className={styles.options}>
          {levels.map((l) => (
            <button
              key={l.value}
              type="button"
              role="option"
              aria-selected={l.value === current}
              aria-disabled={l.unavailable || undefined}
              disabled={l.unavailable}
              title={[l.summary, l.note, l.warning && `⚠ ${l.warning}`].filter(Boolean).join("\n")}
              className={cx(styles.item, l.value === current && styles.itemSelected)}
              onClick={() => onSelect(l.value)}
            >
              <span
                className={styles.dot}
                style={{ background: `var(--${trustTone(l.value)})` }}
                aria-hidden="true"
              />
              {l.label}
              {l.warning && (
                <span className={styles.itemWarn} role="img" aria-label="Not supported by this provider">
                  ⚠
                </span>
              )}
            </button>
          ))}
        </div>
        <div className={styles.menuNote}>Changing trust restarts the agent process. The conversation continues.</div>
      </div>
    </Popover>
  );
}

/**
 * Effort: the session's reasoning-effort level, in the harness's native
 * name ("high", "xhigh", "max"…), switched from an upward dropdown of the
 * current model's levels plus "Default" (clears back to the harness's own).
 * Unset, it reads the model's default_effort (or "default"), de-emphasized.
 * The caller hides it entirely for a provider without effort support.
 * Static when the model lists no levels or there's no `onSelect`.
 */
export function EffortSegment({
  effort,
  efforts,
  defaultEffort,
  open,
  onOpen,
  onClose,
  onSelect,
}: SegmentPickerProps & {
  effort?: string;
  efforts: ModelEffort[];
  defaultEffort?: string;
  /** "" = back to the harness default; label is the row's text ("Default (medium)"). */
  onSelect?: (effort: string, label: string) => void;
}) {
  const value = effort || defaultEffort || "default";
  const unset = !effort;
  const title = unset
    ? `Reasoning effort: the harness default${defaultEffort ? ` (${defaultEffort})` : ""}`
    : `Reasoning effort: ${effort}`;
  const label = unset ? `Effort: ${value} (default)` : `Effort: ${value}`;
  const face = (
    <>
      <span className={cx(styles.text, styles.vFull)}>Effort:</span>
      <span className={cx(styles.text, unset && styles.effortUnset)}>{value}</span>
      {unset && defaultEffort && <span className={cx(styles.text, styles.vFull, styles.effortUnset)}>(default)</span>}
    </>
  );

  if (efforts.length === 0 || !onSelect) {
    return (
      <span className={cx(styles.seg, styles.segStatic)} title={title} aria-label={label} data-segment="effort">
        {face}
      </span>
    );
  }

  const defaultLabel = defaultEffort ? `Default (${defaultEffort})` : "Default";
  return (
    <Popover
      open={open}
      onClose={onClose}
      style={UPWARD_LEFT}
      anchor={
        <button
          type="button"
          className={styles.seg}
          aria-haspopup="listbox"
          aria-expanded={open}
          aria-label={label}
          title={title}
          data-segment="effort"
          onClick={() => (open ? onClose() : onOpen())}
        >
          {face}
          <Caret />
        </button>
      }
    >
      <div className={styles.menu}>
        <div className={styles.menuHead}>Reasoning effort</div>
        <div role="listbox" aria-label="Reasoning effort" className={styles.options}>
          <button
            type="button"
            role="option"
            aria-selected={unset}
            title="The harness's own default"
            className={cx(styles.item, unset && styles.itemSelected)}
            onClick={() => onSelect("", defaultLabel.replace(/^Default/, "default"))}
          >
            {defaultLabel}
          </button>
          {efforts.map((e) => (
            <button
              key={e.id}
              type="button"
              role="option"
              aria-selected={e.id === effort}
              title={e.description}
              className={cx(styles.item, e.id === effort && styles.itemSelected)}
              onClick={() => onSelect(e.id, e.id)}
            >
              {e.id}
              {e.description && <span className={styles.itemDetail}>{e.description}</span>}
            </button>
          ))}
        </div>
      </div>
    </Popover>
  );
}
