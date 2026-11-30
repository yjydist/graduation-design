// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DataTable } from "./DataTable";
import { KeyValueList } from "./KeyValueList";

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const columns = [{ key: "id", header: "ID", cell: (row: string) => row }];
function TableFixture({ rows }: { rows: string[] }) {
  return <DataTable caption="Entries" columns={columns} rows={rows} rowKey={(row) => row} pageSize={1} emptyState={null} />;
}

it("resets to the first page when filter results change", async () => {
  const rows = ["first", "second", "third"];
  await act(async () => root.render(<TableFixture rows={rows} />));
  const next = Array.from(host.querySelectorAll("button")).find(
    (button) => button.textContent?.includes("下一页"),
  );
  expect(next).toBeDefined();
  await act(async () => next?.click());
  expect(host.querySelector("tbody")?.textContent).toBe("second");
  await act(async () => root.render(<TableFixture rows={["first", "third"]} />));
  expect(host.querySelector("tbody")?.textContent).toBe("first");
});

it("omits empty values, preserves zero and clears the copy indicator timer when removed", async () => {
  vi.useFakeTimers();
  vi.stubGlobal("navigator", { clipboard: { writeText: vi.fn().mockResolvedValue(undefined) } });
  const clearTimeout = vi.spyOn(globalThis, "clearTimeout");
  await act(async () => root.render(<KeyValueList omitEmpty items={[
    { label: "Empty", value: "" },
    { label: "Zero", value: 0, copyText: "0" },
  ]} />));
  expect(host.textContent).not.toContain("Empty");
  expect(host.querySelector("dd")?.textContent).toBe("0");
  await act(async () => host.querySelector("button")?.click());
  const clearCount = clearTimeout.mock.calls.length;
  await act(async () => root.render(null));
  expect(clearTimeout.mock.calls.length).toBeGreaterThan(clearCount);
});
