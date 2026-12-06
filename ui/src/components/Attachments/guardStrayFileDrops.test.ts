import { describe, expect, it } from "vitest";
import { guardStrayFileDrops } from "./guardStrayFileDrops";

function dragEvent(type: string, types: string[] | null): Event {
  const e = new Event(type, { cancelable: true });
  Object.defineProperty(e, "dataTransfer", { value: types ? { types } : null });
  return e;
}

function guardedDoc(): Document {
  const doc = document.implementation.createHTMLDocument("");
  guardStrayFileDrops(doc);
  return doc;
}

describe("guardStrayFileDrops", () => {
  for (const type of ["dragover", "drop"]) {
    it(`claims a file ${type} so the window doesn't navigate to the file`, () => {
      const doc = guardedDoc();
      const e = dragEvent(type, ["text/plain", "Files"]);
      doc.dispatchEvent(e);
      expect(e.defaultPrevented).toBe(true);
    });

    it(`leaves a non-file ${type} alone`, () => {
      const doc = guardedDoc();
      const e = dragEvent(type, ["text/plain"]);
      doc.dispatchEvent(e);
      expect(e.defaultPrevented).toBe(false);
    });
  }

  it("ignores an event with no dataTransfer", () => {
    const doc = guardedDoc();
    const e = dragEvent("drop", null);
    doc.dispatchEvent(e);
    expect(e.defaultPrevented).toBe(false);
  });
});
