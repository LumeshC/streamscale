import type { ReactNode } from "react";
import { ScrollArea } from "./ScrollArea";

export interface Column<T> {
  key: string;
  header: string;
  render: (row: T) => ReactNode;
  numeric?: boolean;
}

/**
 * Plain accessible table; values are rendered as text (never innerHTML).
 *
 * On phones every row becomes a card: the first column is its title, the others follow with their header beside them
 * (P2-4, styles/table.css). `cards={false}` is for tables that are narrow enough to stay tables. Browsers drop the
 * meaning of a table whose rows are laid out as blocks, so the roles are written out.
 */
export function DataTable<T>({
  columns,
  rows,
  rowKey,
  caption,
  showCaption = false,
  maxHeight = 280,
  cards = true,
}: {
  columns: Column<T>[];
  rows: T[];
  rowKey: (row: T) => string | number;
  caption: string;
  showCaption?: boolean;
  /** In pixels, or "none" for as long as it is. */
  maxHeight?: number | "none";
  cards?: boolean;
}) {
  return (
    <ScrollArea label={caption} maxHeight={maxHeight === "none" ? undefined : maxHeight}>
      <table className={cards ? "data cards" : "data"} role="table">
        <caption className={showCaption ? undefined : "sr-only"}>{caption}</caption>
        <thead role="rowgroup">
          <tr role="row">
            {columns.map((c) => (
              <th key={c.key} scope="col" role="columnheader" className={c.numeric ? "num" : undefined}>
                {c.header}
              </th>
            ))}
          </tr>
        </thead>
        <tbody role="rowgroup">
          {rows.map((r) => (
            <tr key={rowKey(r)} role="row">
              {columns.map((c) => (
                <td key={c.key} role="cell" data-label={c.header} className={c.numeric ? "num" : undefined}>
                  <div>{c.render(r)}</div>
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </ScrollArea>
  );
}
