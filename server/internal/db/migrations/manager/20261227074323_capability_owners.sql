-- Who writes a capability's data, the hub's built-in or the extension that takes over from it (docs/extensions/lark-migration.md
-- "Switching writers"). generation grows by one at every change of owner, and a write that began under another generation
-- is refused in its own transaction. A capability without a row belongs to the built-in. Its first write adds the row, so
-- that there is one to lock. The owners are larksyncwire.OwnerBuiltin and larksyncwire.OwnerExtension.
CREATE TABLE IF NOT EXISTS capability_owners (
    capability text PRIMARY KEY CHECK (capability <> ''),
    owner text NOT NULL CHECK (owner IN ('builtin', 'extension')),
    generation bigint NOT NULL CHECK (generation >= 1),
    updated_at timestamptz NOT NULL DEFAULT now()
);
