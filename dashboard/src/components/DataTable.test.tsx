import { render, screen, within } from "@testing-library/react";
import { expect, it } from "vitest";
import { DataTable } from "./DataTable";

const columns = [
  { key: "name", header: "Name", render: (r: { name: string; n: number }) => r.name },
  { key: "n", header: "Problems", numeric: true, render: (r: { name: string; n: number }) => r.n },
];
const rows = [{ name: "Shop", n: 3 }];

it("gives every cell its header for the cards on phones", () => {
  render(<DataTable caption="Websites" rows={rows} rowKey={(r) => r.name} columns={columns} />);
  const table = screen.getByRole("table", { name: "Websites" });
  expect(table).toHaveClass("cards");
  expect(within(table).getAllByRole("cell").map((c) => c.getAttribute("data-label"))).toEqual(["Name", "Problems"]);
});

it("writes the table roles out, because browsers drop them from rows laid out as blocks", () => {
  render(<DataTable caption="Websites" rows={rows} rowKey={(r) => r.name} columns={columns} />);
  const table = screen.getByRole("table");
  expect(table.querySelectorAll("tr:not([role=row]), td:not([role=cell]), th:not([role=columnheader]), :is(thead, tbody):not([role=rowgroup])")).toHaveLength(0);
});

it("stays a table on request and limits its height only when asked", () => {
  const { container, rerender } = render(
    <DataTable caption="Days" cards={false} maxHeight="none" rows={rows} rowKey={(r) => r.name} columns={columns} />,
  );
  expect(screen.getByRole("table")).not.toHaveClass("cards");
  const area = container.querySelector<HTMLElement>(".table-wrap")!;
  expect(area.style.getPropertyValue("--table-height")).toBe("");
  rerender(<DataTable caption="Days" maxHeight={300} rows={rows} rowKey={(r) => r.name} columns={columns} />);
  expect(area.style.getPropertyValue("--table-height")).toBe("300px");
});
