import { useState } from "react";

/** During search, start expanded but keep manual folds local to the search session. */
export function useTodoSearchFold(folded: boolean, toggle: () => void, forceOpen?: boolean): [boolean, () => void] {
  const [temporaryFolded, setTemporaryFolded] = useState(false);
  if (!forceOpen && temporaryFolded) setTemporaryFolded(false);
  return forceOpen ? [temporaryFolded, () => setTemporaryFolded((v) => !v)] : [folded, toggle];
}
