-- Which extension has a capability whose owner is 'extension': its public id (docs/extensions/lark-migration.md "Switching
-- writers"). It is written and cleared in the transaction that changes the owner, which refuses an empty one. It means
-- nothing while the owner is 'builtin': a release from before this column takes a capability back without clearing it.
ALTER TABLE capability_owners ADD COLUMN IF NOT EXISTS extension_id text NOT NULL DEFAULT '';
