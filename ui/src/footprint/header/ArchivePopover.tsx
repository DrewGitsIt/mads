// "Recently cleaned": branch tips archived before a cleanup deleted them
// (kept 30 days, docs/FOOTPRINT-DESIGN.md), each restorable as a branch.
import { useCallback, useState } from "react";
import { Button } from "../../components/Button/Button";
import { Popover } from "../../components/Popover/Popover";
import type { FootprintArchived } from "../../router/types";
import { baseName } from "../model";
import { formatShortDate } from "../shared/format";
import type { FootprintClient } from "../useFootprint";
import styles from "./ArchivePopover.module.css";

export interface ArchivePopoverProps {
  client: Pick<
    FootprintClient,
    "listFootprintArchive" | "restoreFootprintArchive"
  >;
  /** After a restore: the surface toasts and re-reads the snapshot. */
  onRestored: (entry: FootprintArchived, branch: string) => void;
  onError: (message: string) => void;
}

export function ArchivePopover({
  client,
  onRestored,
  onError,
}: ArchivePopoverProps) {
  const [open, setOpen] = useState(false);
  const [entries, setEntries] = useState<FootprintArchived[] | null>(null);
  const [busyRef, setBusyRef] = useState<string | null>(null);

  const load = useCallback(() => {
    client
      .listFootprintArchive()
      .then(setEntries)
      .catch((e: unknown) => {
        setEntries([]);
        onError(e instanceof Error ? e.message : String(e));
      });
  }, [client, onError]);

  function toggle() {
    if (!open) load();
    setOpen(!open);
  }

  async function restore(entry: FootprintArchived) {
    setBusyRef(entry.ref);
    try {
      const { branch } = await client.restoreFootprintArchive(
        entry.repo,
        entry.ref,
      );
      onRestored(entry, branch);
      load();
    } catch (e) {
      onError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusyRef(null);
    }
  }

  return (
    <Popover
      open={open}
      onClose={() => setOpen(false)}
      className={styles.popover}
      anchor={
        <Button variant="ghost" size="sm" aria-expanded={open} onClick={toggle}>
          Recently cleaned
        </Button>
      }
    >
      <div className={styles.head}>Recently cleaned</div>
      <div className={styles.sub}>
        Branch tips are kept 30 days after a cleanup.
      </div>
      {entries === null ? (
        <div className={styles.empty}>Loading…</div>
      ) : entries.length === 0 ? (
        <div className={styles.empty}>
          Nothing cleaned up in the last 30 days.
        </div>
      ) : (
        <ul className={styles.list} aria-label="Archived branches">
          {entries.map((e) => (
            <li key={`${e.repo}|${e.ref}`} className={styles.row}>
              <div className={styles.text}>
                <div className={styles.branch}>{e.branch}</div>
                <div className={styles.meta}>
                  {baseName(e.repo)} · cleaned {formatShortDate(e.archived_at)}{" "}
                  · kept until {formatShortDate(e.expires_at)}
                </div>
                {e.subject && <div className={styles.subject}>{e.subject}</div>}
              </div>
              <Button
                size="sm"
                disabled={busyRef === e.ref}
                onClick={() => void restore(e)}
                aria-label={`Restore ${e.branch}`}
              >
                Restore
              </Button>
            </li>
          ))}
        </ul>
      )}
    </Popover>
  );
}
