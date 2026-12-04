// Package spaceprofile reads what a space's configuration says about supervision (the unified dispatch and
// supervision design, section 3.5, SpaceProfile): the conversation that supervises the space, which a track sets in
// its config_override as "supervisor" beside its kind's supervision option. It is the one source of a space's
// supervisor on a card's custody chain; no direction is needed to set one.
//
//persona:layer library
package spaceprofile

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

// Key is the config_override field that names a space's supervisor conversation.
const Key = "supervisor"

// maxID bounds a conversation id a space may name.
const maxID = 200

// errSupervisor is what a supervisor that is not a conversation id is refused with.
var errSupervisor = errors.New(`supervisor: a conversation id ("" for none), without spaces`)

// CheckSupervisor checks the raw "supervisor" value of a config_override: a JSON string, empty (none) or a
// conversation id of at most maxID characters without white space.
func CheckSupervisor(raw json.RawMessage) error {
	var id string
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&id); err != nil || len(id) > maxID || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
		return errSupervisor
	}
	return nil
}

// Supervisor is the conversation that supervises a space whose kind's supervision option is supervision and whose
// track override is override: "" when the option is "none", the override names none or does not read.
func Supervisor(supervision string, override []byte) string {
	if supervision == "none" || len(bytes.TrimSpace(override)) == 0 {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(override, &fields) != nil || CheckSupervisor(fields[Key]) != nil {
		return ""
	}
	var id string
	_ = json.Unmarshal(fields[Key], &id)
	return id
}
