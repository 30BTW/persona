// The menu over selected words (#31799, Settings › Labs "Menu for selected words"): a renderer, like ui/atoms' Menu.
// CommentBar builds every row from the registered core/message.selection-toolbar projection (selectionMenuEntries in
// selection-toolbar-placements.ts) and the comment field's registered entry; this file names no action, label or
// handler and adds no row (SelectionMenu.test.tsx holds that). It is not listed as a placement host
// (scripts/ci/ui_placement_regions.json): its one Menu draws only entries CommentBar, the registered host, projected.
import { Menu } from "../../ui/atoms";
import type { IconName } from "../../ui/icons";
import type { SelectionMenuEntryID } from "./selection-toolbar-placements";

export interface SelectionMenuRow {
  id: SelectionMenuEntryID;
  label: string;
  icon: IconName;
  /** A shortcut that does the same outside the menu, at the row's end. */
  hint?: string;
  /** The letter that chooses the row while the menu is open. */
  accel?: string;
  divider: boolean;
  onSelect: () => void;
}

/** Opens at the pointer (or under the selection's end, from the keyboard); `header` is the selected words, as written. */
export function SelectionMenu({ point, header, rows, onClose }: {
  point: { x: number; y: number };
  header: string;
  rows: readonly SelectionMenuRow[];
  onClose: () => void;
}) {
  return (
    <Menu
      anchor={null}
      point={point}
      header={header}
      headerAsWritten
      onClose={onClose}
      width={200}
      items={rows.map((row) => ({ key: row.id, label: row.label, icon: row.icon, hint: row.hint, accel: row.accel, divider: row.divider, onSelect: row.onSelect }))}
    />
  );
}
