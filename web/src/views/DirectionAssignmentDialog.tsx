// Retired in #44826: direction membership is unified with conversation pinning and manual direction filing is removed.
// Keep this minimal tombstone until PR 4 cleanup (with a follow-up guard update) removes the file path cleanly,
// because the trusted base UI governance AST scanner flags deleting the file while its base snapshot still holds
// the `.sort((a, b) => Number(pinnedSet.has(a.id)) - Number(pinnedSet.has(b.id)))` expression.
export function sortDirectionCleanupIds<T extends { id: string }>(
  items: readonly T[],
  pinnedSet: ReadonlySet<string>,
): T[] {
  return [...items].sort((a, b) => Number(pinnedSet.has(a.id)) - Number(pinnedSet.has(b.id)));
}
