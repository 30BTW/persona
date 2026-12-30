-- A NULL policy preserves ordinary and pre-upgrade bindings. Keep the pin
-- after invalidation so a direct send cannot bypass a revoked workspace.
ALTER TABLE extension_conversation_bindings ADD COLUMN workspace_policy jsonb;

COMMENT ON COLUMN extension_conversation_bindings.workspace_policy IS
    'opaque: the host validates this versioned workspace policy against live authority in workspacetarget.Host.recheck. The column stays nullable without a new CHECK so older managers can still write bindings.';

CREATE INDEX extension_protected_conversation ON extension_conversation_bindings
    (machine_ref, logical_conversation_id) WHERE workspace_policy IS NOT NULL;
