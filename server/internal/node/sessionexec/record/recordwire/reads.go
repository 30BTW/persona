//persona:layer contract
package recordwire

import "github.com/nwverse/persona/server/internal/proto"

// LostTasks are the background tasks a conversation had and where it ran.
type LostTasks struct {
	Cwd   string
	Tasks []string
}

// ModelSession is what model recovery reads of a session.
type ModelSession struct {
	Launcher             string
	Main, FollowsSetting bool
	FromRecovery         bool
	Recovery             *proto.ModelRecovery
}
