import { act, render, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { palettes } from "../../tokens/palettes";
import { DeviceSigil } from "./DeviceSigil";

const FP = "ZKLYCEWKDO64V6WCGGZZUI64JWTYN37YCR6E44VZQB3YLL7OJC5Q";
const tile = (c: HTMLElement) => c.querySelector("svg > rect")!;

afterEach(() => {
  delete document.documentElement.dataset.theme;
});

describe("DeviceSigil", () => {
  it("is the device's palette accent in this window's theme, and follows it", async () => {
    document.documentElement.dataset.theme = "dark";
    const { container } = render(<DeviceSigil fingerprint={FP} palette="synthwave" />);
    expect(tile(container).getAttribute("fill")).toBe(palettes.synthwave.dark.accent);
    expect(container.querySelectorAll("svg > rect").length).toBe(1 + 15); // the tile + its set cells
    expect(container.querySelectorAll("svg > rect")[1].getAttribute("fill")).toBe(palettes.synthwave.dark.accentInk);
    await act(async () => {
      document.documentElement.dataset.theme = "light";
    });
    await waitFor(() => expect(tile(container).getAttribute("fill")).toBe(palettes.synthwave.light.accent));
  });

  it("is neutral for a palette this build doesn't know, or none", () => {
    for (const palette of ["some-future-palette", undefined]) {
      const { container, unmount } = render(<DeviceSigil fingerprint={FP} palette={palette} />);
      expect(tile(container).getAttribute("fill")).toBe("var(--text3)");
      unmount();
    }
  });

  it("is decorative, and fades when the device isn't answering", () => {
    const { container } = render(<DeviceSigil fingerprint={FP} palette="clay" stale />);
    const root = container.firstElementChild!;
    expect(root.getAttribute("aria-hidden")).toBe("true");
    expect(root.className).toMatch(/stale/);
  });
});
