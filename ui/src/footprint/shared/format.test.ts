import { describe, expect, it } from "vitest";
import { formatBytes } from "./format";

describe("formatBytes", () => {
  it("never shows 1000+ of a smaller unit", () => {
    expect(formatBytes(1023 * 1024 * 1024)).toBe("1.0 GB");
    expect(formatBytes(999 * 1024 * 1024)).toBe("999 MB");
    expect(formatBytes(1023 * 1024)).toBe("1 MB");
    expect(formatBytes(24 * 1024)).toBe("24 KB");
  });

  it("names unknown and absent sizes", () => {
    expect(formatBytes(-1)).toBe("—");
    expect(formatBytes(undefined)).toBe("no folder");
  });
});
