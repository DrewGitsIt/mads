import { useId, useMemo, useRef, useState, type ReactNode } from "react";
import pillStyles from "./pills.module.css";

/** Menus this long get a search field; a shorter one is quicker to scan. */
export const SEARCH_THRESHOLD = 6;

export interface PillMenuItem {
  key: string;
  label: string;
  description?: string;
  /** Hover text, e.g. a description too long for its one line. */
  title?: string;
  /** The PillMenuGroup it sits under; omitted: above every group. */
  group?: string;
  /** Text the search matches besides label and description (a model id, its provider). */
  keywords?: string[];
  selected?: boolean;
  onPick: () => void;
}

export interface PillMenuGroup {
  key: string;
  label: string;
  /** Shown under the label: why the group is empty, or its status. Hidden while searching. */
  note?: ReactNode;
}

export interface PillMenuProps {
  items: PillMenuItem[];
  groups?: PillMenuGroup[];
  /** Kept last whatever the search, e.g. the persona menu's Auto. */
  pinned?: PillMenuItem;
  placeholder: string;
  /** Shown when nothing exists yet (not when a search matches nothing). */
  empty?: ReactNode;
  /** Below the list, e.g. a link to Settings. */
  footer?: ReactNode;
  /**
   * A second pane right of the list, under the same search field (the model
   * menu's effort levels). → from the search field (caret at the end) moves
   * focus into it: its checked row, else its first; the pane's own ← comes
   * back (focusPillMenuList).
   */
  aside?: ReactNode;
  className?: string;
}

function matches(item: PillMenuItem, query: string): boolean {
  const q = query.toLowerCase();
  return [item.label, item.description, ...(item.keywords ?? [])].some((s) => s?.toLowerCase().includes(q));
}

/** The label with the query's first occurrence marked, as the mockup's bold run. */
function highlighted(label: string, query: string): ReactNode {
  const at = query ? label.toLowerCase().indexOf(query.toLowerCase()) : -1;
  if (at < 0) return label;
  return (
    <>
      {label.slice(0, at)}
      <mark className={pillStyles.searchMatch}>{label.slice(at, at + query.length)}</mark>
      {label.slice(at + query.length)}
    </>
  );
}

/**
 * The option list the Persona and Model pills share: grouped rows with an
 * optional description each, and past SEARCH_THRESHOLD rows a search field
 * that takes focus when the menu opens. ↑/↓ move through what's shown,
 * Enter picks the highlighted row (the top match by default), and Escape
 * clears a search before it closes the menu. An `aside` pane sits right of
 * the list; → (from the field with the caret at the end, or from a row)
 * moves into it.
 */
export function PillMenu({ items, groups = [], pinned, placeholder, empty, footer, aside, className }: PillMenuProps) {
  const [query, setQuery] = useState("");
  const asideRef = useRef<HTMLDivElement>(null);
  const [active, setActive] = useState(0);
  const listId = useId();
  const searchable = items.length + (pinned ? 1 : 0) > SEARCH_THRESHOLD;
  const q = query.trim();

  const shown = useMemo(() => (q ? items.filter((i) => matches(i, q)) : items), [items, q]);
  const ungrouped = shown.filter((i) => !i.group || !groups.some((g) => g.key === i.group));
  const grouped = groups
    .map((g) => ({ group: g, rows: shown.filter((i) => i.group === g.key) }))
    // A search hides the groups it emptied; at rest an empty group stays, its note says why.
    .filter(({ rows }) => !q || rows.length > 0);
  // Keyboard order is display order: ungrouped, each group, then the pinned row.
  const order = [...ungrouped, ...grouped.flatMap(({ rows }) => rows), ...(pinned ? [pinned] : [])];
  const activeIndex = Math.min(active, order.length - 1);

  function pick(item: PillMenuItem | undefined) {
    if (!item) return;
    item.onPick();
  }

  function row(item: PillMenuItem) {
    const index = order.indexOf(item);
    return (
      <button
        key={item.key}
        id={`${listId}-${index}`}
        type="button"
        title={item.title}
        data-selected={item.selected ? "" : undefined}
        className={[
          pillStyles.option,
          item.selected ? pillStyles.optionSelected : "",
          searchable && q && index === activeIndex ? pillStyles.optionActive : "",
        ]
          .filter(Boolean)
          .join(" ")}
        onClick={() => pick(item)}
        onKeyDown={(e) => {
          // A short menu has no search field: → from a row reaches the aside.
          if (e.key !== "ArrowRight" || !aside) return;
          const target = focusTarget(asideRef.current);
          if (target) {
            e.preventDefault();
            target.focus();
          }
        }}
      >
        <span className={pillStyles.optionLabel}>{highlighted(item.label, q)}</span>
        {item.description && <span className={pillStyles.optionDescriptionLine}>{item.description}</span>}
      </button>
    );
  }

  const list = (
    <div id={listId} className={pillStyles.searchList} data-pill-list="">
      {items.length === 0 && empty}
      {ungrouped.map(row)}
      {grouped.map(({ group, rows }) => (
        <div key={group.key}>
          <div className={pillStyles.groupLabel}>{group.label}</div>
          {!q && group.note}
          {rows.map(row)}
        </div>
      ))}
      {q && order.length === (pinned ? 1 : 0) && <div className={pillStyles.groupNote}>No match for “{q}”</div>}
      {pinned && row(pinned)}
    </div>
  );

  return (
    <div
      className={[pillStyles.menu, pillStyles.searchMenu, aside ? pillStyles.withAside : "", className]
        .filter(Boolean)
        .join(" ")}
      data-pill-menu=""
    >
      {searchable && (
        <div className={pillStyles.search}>
          <span aria-hidden="true">⌕</span>
          <input
            type="search"
            // Opening the menu is asking to choose: typing narrows it at once.
            autoFocus
            aria-label={placeholder}
            aria-controls={listId}
            aria-activedescendant={q && order.length > 0 ? `${listId}-${activeIndex}` : undefined}
            placeholder={placeholder}
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setActive(0);
            }}
            onKeyDown={(e) => {
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                const step = e.key === "ArrowDown" ? 1 : -1;
                setActive((activeIndex + step + order.length) % Math.max(order.length, 1));
              } else if (
                e.key === "ArrowRight" &&
                aside &&
                e.currentTarget.selectionStart === e.currentTarget.value.length
              ) {
                const target = focusTarget(asideRef.current);
                if (target) {
                  e.preventDefault();
                  target.focus();
                }
              } else if (e.key === "Enter") {
                e.preventDefault();
                pick(order[activeIndex]);
              } else if (e.key === "Escape" && query) {
                // The Popover closes on Escape at the document; a search
                // in progress is cleared first, and the next Escape closes.
                e.stopPropagation();
                setQuery("");
                setActive(0);
              }
            }}
          />
          {query && <span className={pillStyles.searchHint}>esc</span>}
        </div>
      )}
      {aside ? (
        <div className={pillStyles.panes}>
          {list}
          <div ref={asideRef} className={pillStyles.aside} data-pill-aside="">
            {aside}
          </div>
        </div>
      ) : (
        list
      )}
      {footer}
    </div>
  );
}

/** The aside's checked row, else its first. */
function focusTarget(root: HTMLElement | null): HTMLElement | null {
  return root?.querySelector<HTMLElement>('[aria-checked="true"]') ?? root?.querySelector<HTMLElement>("button") ?? null;
}

/**
 * Focus back from an aside to the menu it sits in: the search field when
 * there is one, else the list's selected row, else its first.
 */
export function focusPillMenuList(from: HTMLElement): void {
  const menu = from.closest("[data-pill-menu]");
  const target =
    menu?.querySelector<HTMLElement>("input[type=search]") ??
    menu?.querySelector<HTMLElement>("[data-pill-list] [data-selected]") ??
    menu?.querySelector<HTMLElement>("[data-pill-list] button");
  target?.focus();
}
