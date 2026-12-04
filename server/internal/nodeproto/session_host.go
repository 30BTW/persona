package nodeproto

// SessionHost announces that every running session on the node belongs to an
// independent SessionHost process outliving the node, and that node updates
// hand over all sessions atomically under the persona.handover/v2 contract
// (server/internal/sessionhost) without waiting for idle, reporting handover
// counts, generation and manifest digests in node.info.handover.
//
// It is intentionally kept out of Announced until the node-side handover
// coordinator lands so nodes built before then do not falsely claim support.
// Older nodes omit it and keep the legacy deploy path (devices/deploy_legacy.go).
const SessionHost = "session_host_v1"
