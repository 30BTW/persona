package secondopinionadapt

import "github.com/nwverse/persona/server/internal/modapi"

const larkModuleID = "second-opinion"

// LarkModules is the minimal kernel view LarkPort needs to gate the port on the
// second-opinion module being loaded.
type LarkModules interface {
	Loaded(id string) bool
	SecondOpinion() modapi.SecondOpinionPort
}

// LarkPort is the constructor-built read-only adapter promoted through the root's
// thin larkHost so internal/modules/lark reaches SecondOpinionPort only through
// internal/modapi, without adding Service fields, root methods, or package globals.
type LarkPort struct {
	modules func() LarkModules
}

// NewLarkPort binds a lazy resolver for the service's module kernel.
func NewLarkPort(modules func() LarkModules) LarkPort {
	return LarkPort{modules: modules}
}

// SecondOpinion returns the active SecondOpinionPort while the second-opinion
// module is loaded, or nil when built out or switched off.
func (p LarkPort) SecondOpinion() modapi.SecondOpinionPort {
	if p.modules == nil {
		return nil
	}
	m := p.modules()
	if m == nil || !m.Loaded(larkModuleID) {
		return nil
	}
	return m.SecondOpinion()
}
