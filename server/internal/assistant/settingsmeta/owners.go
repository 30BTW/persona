package settingsmeta

// Every package that describes its own settings (package describe). The catalog is read here as a whole, so a described
// setting whose package is not linked would be missing.
import (
	_ "github.com/nwverse/persona/server/internal/assistant/archiveread"
	_ "github.com/nwverse/persona/server/internal/assistant/convswitch"
	_ "github.com/nwverse/persona/server/internal/assistant/idleclose"
	_ "github.com/nwverse/persona/server/internal/assistant/maincompact"
	_ "github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	_ "github.com/nwverse/persona/server/internal/assistant/settings/idlecompact"
	_ "github.com/nwverse/persona/server/internal/assistant/settings/processpolicy"
	_ "github.com/nwverse/persona/server/internal/assistant/settings/prvalidation"
	_ "github.com/nwverse/persona/server/internal/assistant/toolscope"
	_ "github.com/nwverse/persona/server/internal/assistant/watchstall"
)
