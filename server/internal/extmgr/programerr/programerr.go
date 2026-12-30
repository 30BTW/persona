// Package programerr tells what an extension's program says to people when a call of it fails from what it says to
// developers. No view was drawn or refused then.
//
//persona:layer library
package programerr

import (
	"cmp"
	"errors"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// uncoded stands for the code of an error that has none.
	uncoded = "uncoded"
	// unavailable is the code extensions refuse with while they cannot do something (Health does while it is held).
	unavailable = "unavailable"
)

type failed struct {
	error
	message string // for people
}

func (e failed) Unwrap() error { return e.error }

// Mark marks err as the answer of a program that was called, for Message, and returns its code for the log. The text is
// not for the log: it may be personal.
//
// Only the message of permission_denied and unavailable is for people; an extension writes it for them. Every other
// code, invalid and the SDKs' own included, also comes with parser errors, paths and what the user typed.
func Mark(err error) (marked error, code string) {
	code = uncoded
	var answer *rpc.Error
	if errors.As(err, &answer) {
		code = cmp.Or(answer.Code, code)
	}
	message := ""
	switch code {
	case wire.ErrorCodePermissionDenied, unavailable:
		if strings.TrimSpace(answer.Message) != "" {
			message = answer.Message
		}
	}
	return failed{error: err, message: message}, code
}

// Message is what a failed program said to people, as it said it: empty when that is nothing. ok is false when err is
// not a program's.
func Message(err error) (message string, ok bool) {
	var program failed
	ok = errors.As(err, &program)
	return program.message, ok
}
