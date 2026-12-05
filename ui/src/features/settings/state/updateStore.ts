import { useSyncExternalStore } from "react";
import type { UpdateStatus } from "../../../router/types";

// The last /update/status anyone read. The About card publishes into it, and
// the rail's update dot reads it, so the dot follows what Settings did without
// a second request. Nothing here fetches.
let current: UpdateStatus | null = null;
const listeners = new Set<() => void>();

export function setUpdateStatus(next: UpdateStatus | null): void {
  current = next;
  for (const l of listeners) l();
}

export function getUpdateStatus(): UpdateStatus | null {
  return current;
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

export function useUpdateStatusSnapshot(): UpdateStatus | null {
  return useSyncExternalStore(subscribe, getUpdateStatus, getUpdateStatus);
}

// "What's new" (the update toast, the post-update confirmation) opens
// Settings → About with the release notes in view. It can't scroll to notes
// that aren't rendered yet (About checks on open), so the request is a counter
// About watches: it scrolls once the notes exist.
let notesFocus = 0;
let notesPending = false;
const notesListeners = new Set<() => void>();

export function requestNotesFocus(): void {
  notesFocus += 1;
  notesPending = true;
  for (const l of notesListeners) l();
}

function subscribeNotes(l: () => void): () => void {
  notesListeners.add(l);
  return () => notesListeners.delete(l);
}

const getNotesFocus = () => notesFocus;

export function useNotesFocusRequest(): number {
  return useSyncExternalStore(subscribeNotes, getNotesFocus, getNotesFocus);
}

/** True once per request: the About card calls it when its notes are on screen, then scrolls to them. */
export function consumeNotesFocus(): boolean {
  const was = notesPending;
  notesPending = false;
  return was;
}
