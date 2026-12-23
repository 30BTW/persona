package healthhost

// Strength has no public HTTP surface of its own: its legacy subpages and actions travel through POST /intake/ui.
// Catalog images remain the Manager's narrow, token-validated read-only handler because old media tokens predate the
// plugin and must not be widened into arbitrary file access.
func strengthCompatRoutes() []compatRoute { return nil }
