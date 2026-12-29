// Package choicetest builds the saved feature choices the assistant's tests start from.
//
//persona:layer testkit
package choicetest

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Labs are saved choices holding only these shared UI ones.
func Labs(labs assistantwire.UILabs) (s featurechoice.Settings) {
	_ = s.EditLabs(func(saved *assistantwire.UILabs) error { *saved = labs; return nil })
	return s
}

// Trial are saved choices holding only this one.
func Trial(name string, on bool) (s featurechoice.Settings) {
	s.Try(name, &on)
	return s
}
