package hub

import "github.com/nwverse/persona/server/internal/lazyre"

// Bus token identifiers are distinct from device credentials. The creation and revocation handlers live in bus.go.
const busTokenPrefix = "jb_"

var busManagerID = lazyre.New(`^[a-z][a-z0-9-]{0,31}$`)
