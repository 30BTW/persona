package larkcli

import "time"

// Zone is the zone lark-cli prints wall-clock times in ("2006-01-02 15:04"): the zone of the machine running it. That
// is the one place the machine's zone is right here (internal/tzguard allows this file).
func Zone() *time.Location { return time.Local }
