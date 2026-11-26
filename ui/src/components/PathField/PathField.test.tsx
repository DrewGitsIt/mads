import { afterEach, describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { PathField, type PathFieldProps } from "./PathField";
import type { DirCompletion } from "../../router/types";

function stubPicker(result: string | null) {
  const pickDirectory = vi.fn().mockResolvedValue(result);
  window.mads = { dialog: { pickDirectory } };
  return pickDirectory;
}

describe("PathField", () => {
  afterEach(() => {
    delete window.mads;
  });

  it("is a plain text field outside the desktop app", () => {
    const onChange = vi.fn();
    render(<PathField aria-label="Path" value="" onChange={onChange} />);
    expect(screen.queryByText("Browse…")).toBeNull();
    fireEvent.change(screen.getByLabelText("Path"), { target: { value: "~/repo" } });
    expect(onChange).toHaveBeenCalledWith("~/repo");
  });

  it("fills the field from the native folder chooser, starting at the typed path", async () => {
    const pickDirectory = stubPicker("/home/me/repo/mads");
    const onChange = vi.fn();
    render(<PathField aria-label="Path" value="/home/me" onChange={onChange} dialogTitle="Pick" />);
    fireEvent.click(screen.getByText("Browse…"));
    await waitFor(() => expect(onChange).toHaveBeenCalledWith("/home/me/repo/mads"));
    expect(pickDirectory).toHaveBeenCalledWith({ title: "Pick", defaultPath: "/home/me" });
  });

  it("routes a chosen folder to onPick when given, and ignores a cancel", async () => {
    stubPicker(null);
    const onChange = vi.fn();
    const onPick = vi.fn();
    const { rerender } = render(
      <PathField aria-label="Path" value="" onChange={onChange} onPick={onPick} />,
    );
    fireEvent.click(screen.getByText("Browse…"));
    await waitFor(() => expect(window.mads?.dialog?.pickDirectory).toHaveBeenCalled());
    expect(onPick).not.toHaveBeenCalled();

    stubPicker("/srv/x");
    rerender(<PathField aria-label="Path" value="" onChange={onChange} onPick={onPick} />);
    fireEvent.click(screen.getByText("Browse…"));
    await waitFor(() => expect(onPick).toHaveBeenCalledWith("/srv/x"));
    expect(onChange).not.toHaveBeenCalled();
  });
});

/** A PathField holding its own value, as FolderPill does. */
function Controlled(props: Omit<PathFieldProps, "value" | "onChange"> & { initial?: string; onValue?: (v: string) => void }) {
  const { initial = "", onValue, ...rest } = props;
  const [value, setValue] = useState(initial);
  return (
    <PathField
      aria-label="Path"
      {...rest}
      value={value}
      onChange={(v) => {
        setValue(v);
        onValue?.(v);
      }}
    />
  );
}

const repo: DirCompletion[] = [
  { name: "mads", path: "/home/me/repo/mads" },
  { name: "mads-ui", path: "/home/me/repo/mads-ui" },
  { name: "Maps", path: "/home/me/repo/Maps" },
];

/** complete over a fixed table: every prefix gets the folders whose name extends its last segment. */
function completeFrom(list: DirCompletion[]) {
  return vi.fn(async (prefix: string) => {
    const seg = prefix.slice(prefix.lastIndexOf("/") + 1).toLowerCase();
    return list.filter((c) => c.name.toLowerCase().startsWith(seg));
  });
}

function ghost() {
  return screen.getByTestId("path-ghost").textContent;
}

function type(value: string) {
  const input = screen.getByLabelText("Path") as HTMLInputElement;
  fireEvent.change(input, { target: { value } });
  input.setSelectionRange(value.length, value.length);
  return input;
}

describe("PathField completion", () => {
  it("asks once typing pauses, and ignores an answer for older input", async () => {
    const answers: Record<string, (v: DirCompletion[]) => void> = {};
    const signals: Record<string, AbortSignal> = {};
    const complete = vi.fn(
      (prefix: string, signal: AbortSignal) =>
        new Promise<DirCompletion[]>((resolve) => {
          answers[prefix] = resolve;
          signals[prefix] = signal;
        }),
    );
    render(<Controlled complete={complete} />);
    type("/home/me/repo/m");
    type("/home/me/repo/ma");
    await waitFor(() => expect(complete).toHaveBeenCalledTimes(1));
    expect(complete).toHaveBeenCalledWith("/home/me/repo/ma", expect.any(AbortSignal));

    type("/home/me/repo/map");
    await waitFor(() => expect(complete).toHaveBeenCalledTimes(2));
    expect(signals["/home/me/repo/ma"].aborted).toBe(true);
    answers["/home/me/repo/map"]([repo[2]]);
    answers["/home/me/repo/ma"](repo.slice(0, 2));
    await waitFor(() => expect(ghost()).toBe("s"));
    expect(screen.queryByRole("listbox")).toBeNull();
  });

  it("accepts the ghost with Tab or → at the end, adding a /", async () => {
    const complete = completeFrom(repo);
    const onValue = vi.fn();
    render(<Controlled complete={complete} onValue={onValue} />);
    let input = type("/home/me/repo/mad");
    await waitFor(() => expect(ghost()).toBe("s"));
    fireEvent.keyDown(input, { key: "Tab" });
    expect(onValue).toHaveBeenLastCalledWith("/home/me/repo/mads/");

    input = type("~/repo/MA");
    await waitFor(() => expect(ghost()).toBe("ds"));
    input.setSelectionRange(2, 2);
    fireEvent.keyDown(input, { key: "ArrowRight" });
    expect(onValue).toHaveBeenLastCalledWith("~/repo/MA");
    input.setSelectionRange(9, 9);
    fireEvent.keyDown(input, { key: "ArrowRight" });
    expect(onValue).toHaveBeenLastCalledWith("~/repo/mads/");
  });

  it("moves through the list with ↑/↓, the ghost following", async () => {
    const onValue = vi.fn();
    render(<Controlled complete={completeFrom(repo)} onValue={onValue} />);
    const input = type("/home/me/repo/m");
    await waitFor(() => expect(screen.getAllByRole("option")).toHaveLength(3));
    expect(ghost()).toBe("ads");
    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(ghost()).toBe("ads-ui");
    expect(screen.getByRole("option", { selected: true }).textContent).toContain("mads-ui");
    fireEvent.keyDown(input, { key: "ArrowDown" });
    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(ghost()).toBe("ads");
    fireEvent.keyDown(input, { key: "ArrowUp" });
    expect(ghost()).toBe("aps");
    fireEvent.keyDown(input, { key: "Tab" });
    expect(onValue).toHaveBeenLastCalledWith("/home/me/repo/Maps/");
  });

  it("leaves Enter to the host, picking exactly what's typed", async () => {
    const onKeyDown = vi.fn();
    const onValue = vi.fn();
    render(<Controlled complete={completeFrom(repo)} onValue={onValue} onKeyDown={onKeyDown} />);
    const input = type("/home/me/repo/ma");
    await waitFor(() => expect(ghost()).toBe("ds"));
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onKeyDown).toHaveBeenCalledWith(expect.objectContaining({ key: "Enter" }));
    expect(onValue).toHaveBeenLastCalledWith("/home/me/repo/ma");
  });

  it("clears suggestions on the first Escape and lets the next one through", async () => {
    const outer = vi.fn();
    document.addEventListener("keydown", outer);
    try {
      render(<Controlled complete={completeFrom(repo)} />);
      const input = type("/home/me/repo/m");
      await waitFor(() => expect(screen.getByRole("listbox")).toBeTruthy());
      fireEvent.keyDown(input, { key: "Escape" });
      expect(screen.queryByRole("listbox")).toBeNull();
      expect(ghost()).toBe("");
      expect(outer).not.toHaveBeenCalled();
      fireEvent.keyDown(input, { key: "Escape" });
      expect(outer).toHaveBeenCalledTimes(1);
    } finally {
      document.removeEventListener("keydown", outer);
    }
  });

  it("lists a bare name's absolute path and accepts it in full", async () => {
    const onValue = vi.fn();
    render(<Controlled complete={completeFrom([repo[0]])} onValue={onValue} />);
    const input = type("mad");
    await waitFor(() => expect(ghost()).toBe("s"));
    expect(screen.getByRole("option").textContent).toContain("/home/me/repo/mads");
    fireEvent.keyDown(input, { key: "Tab" });
    expect(onValue).toHaveBeenLastCalledWith("/home/me/repo/mads/");
  });

  it("chooses a clicked row like a Browse… pick", async () => {
    const onPick = vi.fn();
    render(<Controlled complete={completeFrom(repo)} onPick={onPick} />);
    type("/home/me/repo/m");
    await waitFor(() => expect(screen.getAllByRole("option")).toHaveLength(3));
    fireEvent.click(screen.getByText("/home/me/repo/mads-ui"));
    expect(onPick).toHaveBeenCalledWith("/home/me/repo/mads-ui");
  });

  it("is a plain field without complete", async () => {
    const onKeyDown = vi.fn();
    render(<Controlled onKeyDown={onKeyDown} />);
    const input = type("/home/me/repo/m");
    await new Promise((r) => setTimeout(r, 200));
    expect(screen.queryByTestId("path-ghost")).toBeNull();
    expect(input.getAttribute("role")).toBeNull();
    fireEvent.keyDown(input, { key: "Tab" });
    expect(onKeyDown).toHaveBeenCalledWith(expect.objectContaining({ key: "Tab" }));
  });
});
