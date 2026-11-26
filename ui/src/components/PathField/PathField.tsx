import { useEffect, useId, useRef, useState, type InputHTMLAttributes, type KeyboardEvent } from "react";
import { Button } from "../Button/Button";
import { getDirectoryPicker } from "../../platform/directoryPicker";
import type { DirCompletion } from "../../router/types";
import styles from "./PathField.module.css";

/** How long typing must pause before the field asks for completions. */
export const COMPLETE_DEBOUNCE_MS = 120;
/** At most this many completions are listed under the field. */
const MAX_LISTED = 8;

export interface PathFieldProps
  extends Omit<InputHTMLAttributes<HTMLInputElement>, "value" | "onChange"> {
  value: string;
  onChange: (path: string) => void;
  /** Title of the native folder dialog, e.g. "Choose a repo". */
  dialogTitle?: string;
  /**
   * Called with a folder chosen in the native dialog, instead of onChange —
   * for fields where choosing is the whole act (RepoList adds the repo
   * immediately rather than leaving it in the draft).
   */
  onPick?: (path: string) => void;
  /**
   * Hide "Browse…": the path names a folder on another device (mesh mode),
   * which this machine's native dialog can't show.
   */
  noNativePicker?: boolean;
  /**
   * Folder completions for what's typed (GET /fs/dirs), best first. Given,
   * the field autocompletes like Finder's ⌘⇧G: the best completion's rest
   * shows faded after the caret, the others list under the field, and Tab
   * (or → at the end) accepts it with a trailing "/" to keep drilling. A
   * row clicked is chosen like a Browse… pick.
   */
  complete?: (prefix: string, signal: AbortSignal) => Promise<DirCompletion[]>;
}

/** What's typed after the last "/": the segment a completion's name extends. */
function lastSegment(value: string): string {
  return value.slice(value.lastIndexOf("/") + 1);
}

/** A bare name ("mads", "mads/ui"): completions carry the absolute path it resolves to. */
function isRelative(value: string): boolean {
  return value !== "" && !value.startsWith("/") && !value.startsWith("~");
}

/**
 * The value accepting c leaves in the field. A typed folder keeps its own
 * form ("~/re" → "~/repo/"); a bare name becomes c's absolute path.
 */
function accepted(value: string, c: DirCompletion): string {
  if (isRelative(value)) return `${c.path}/`;
  return `${value.slice(0, value.lastIndexOf("/") + 1)}${c.name}/`;
}

/** The faded rest of c's name after what's typed, or "" when it doesn't extend it. */
function ghostOf(value: string, c: DirCompletion | undefined): string {
  if (!c) return "";
  const seg = lastSegment(value);
  return c.name.toLowerCase().startsWith(seg.toLowerCase()) ? c.name.slice(seg.length) : "";
}

/**
 * A directory path input with a "Browse…" button that opens the native
 * folder chooser. The text input stays: it's how a path gets in outside the
 * desktop app (a browser can't return absolute paths), and typing a known
 * path is often faster than clicking to it. The button only renders when the
 * Electron bridge is present.
 */
export function PathField({
  value,
  onChange,
  dialogTitle,
  onPick,
  noNativePicker,
  complete,
  className,
  ...inputProps
}: PathFieldProps) {
  const picker = noNativePicker ? undefined : getDirectoryPicker();
  const listId = useId();
  const inputRef = useRef<HTMLInputElement>(null);
  const ghostRef = useRef<HTMLDivElement>(null);
  // Completions answer one value; a list for any other is stale and hidden.
  const [found, setFound] = useState<{ for: string; items: DirCompletion[] }>({ for: "", items: [] });
  const [active, setActive] = useState(0);
  // Escape hides the list for the value it was pressed on; typing brings it back.
  const [dismissed, setDismissed] = useState<string>();

  useEffect(() => {
    setActive(0);
    if (!complete || !value.trim()) return;
    const ctrl = new AbortController();
    const timer = setTimeout(() => {
      complete(value, ctrl.signal).then(
        (items) => {
          if (!ctrl.signal.aborted) setFound({ for: value, items });
        },
        () => {}, // an aborted or failed lookup just suggests nothing
      );
    }, COMPLETE_DEBOUNCE_MS);
    return () => {
      clearTimeout(timer);
      ctrl.abort();
    };
  }, [complete, value]);

  const items = complete && found.for === value && dismissed !== value ? found.items.slice(0, MAX_LISTED) : [];
  const current = items[Math.min(active, items.length - 1)];
  const ghost = ghostOf(value, current);
  // One completion of a typed folder says all it has in the ghost; a bare
  // name's still lists, for the absolute path it resolves to.
  const listed = items.length > 1 || (items.length === 1 && isRelative(value)) ? items : [];

  // The ghost overlay mirrors the input, so it scrolls with it.
  useEffect(() => {
    if (ghostRef.current && inputRef.current) ghostRef.current.scrollLeft = inputRef.current.scrollLeft;
  });

  async function browse() {
    const chosen = await picker?.pickDirectory({
      title: dialogTitle,
      defaultPath: value.trim() || undefined,
    });
    if (chosen) (onPick ?? onChange)(chosen);
  }

  function onKeyDown(e: KeyboardEvent<HTMLInputElement>) {
    const input = e.currentTarget;
    const atEnd = input.selectionStart === value.length && input.selectionEnd === value.length;
    if (current && !e.shiftKey && (e.key === "Tab" || (e.key === "ArrowRight" && atEnd))) {
      e.preventDefault();
      onChange(accepted(value, current));
      return;
    }
    if (items.length > 0 && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      setActive((a) => (Math.min(a, items.length - 1) + step + items.length) % items.length);
      return;
    }
    if (items.length > 0 && e.key === "Escape") {
      // Clear the suggestions first; the next Escape reaches whatever
      // closes on it (the Popover listens on the document).
      e.preventDefault();
      e.stopPropagation();
      setDismissed(value);
      return;
    }
    inputProps.onKeyDown?.(e);
  }

  const inputClass = [styles.input, className].filter(Boolean).join(" ");
  const completeProps: InputHTMLAttributes<HTMLInputElement> = complete
    ? {
        role: "combobox",
        "aria-autocomplete": "both",
        "aria-expanded": listed.length > 0,
        "aria-controls": listId,
        "aria-activedescendant": listed.length > 0 && current ? `${listId}-${items.indexOf(current)}` : undefined,
        onKeyDown,
        onScroll: (e) => {
          if (ghostRef.current) ghostRef.current.scrollLeft = e.currentTarget.scrollLeft;
        },
      }
    : {};
  const input = (
    <input
      ref={inputRef}
      type="text"
      spellCheck={false}
      {...inputProps}
      className={inputClass}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      {...completeProps}
    />
  );

  const row = (
    <div className={styles.field}>
      {complete ? (
        <div className={styles.inputWrap}>
          {input}
          <div ref={ghostRef} className={[inputClass, styles.ghost].join(" ")} aria-hidden="true">
            <span className={styles.ghostTyped}>{value}</span>
            <span className={styles.ghostRest} data-testid="path-ghost">
              {ghost}
            </span>
          </div>
        </div>
      ) : (
        input
      )}
      {picker && (
        <Button type="button" variant="secondary" size="sm" onClick={() => void browse()}>
          Browse…
        </Button>
      )}
    </div>
  );
  if (!complete) return row;

  return (
    <div className={styles.completer}>
      {row}
      {listed.length > 0 && (
        <div id={listId} role="listbox" aria-label="Folder completions" className={styles.completions}>
          {listed.map((c, i) => (
            <div
              key={c.path}
              id={`${listId}-${i}`}
              role="option"
              aria-selected={c === current}
              className={[styles.completion, c === current ? styles.completionActive : ""].filter(Boolean).join(" ")}
              title={c.path}
              // Keep focus in the input; a click chooses the folder.
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => (onPick ?? onChange)(c.path)}
            >
              <span className={styles.completionName}>{c.name}</span>
              <span className={styles.completionPath}>{c.path}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
