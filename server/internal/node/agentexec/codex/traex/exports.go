package traex

// Exported aliases keep the record shapes reachable from the node delegation shims while the struct
// definitions stay unexported: a library package starts at zero exported-field records.
type Thread = thread
type Meta = meta
type OwnerDeps = ownerDeps
type OwnerSet = ownerSet
