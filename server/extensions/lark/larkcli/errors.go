package larkcli

import (
	"errors"
	"sort"
	"strings"
)

// Failure is an error of lark-cli's that tells its category: this package's Error, and the one a host makes instead
// (Runner.Adapt).
type Failure interface {
	error
	LarkCLIFailure() (kind string, missingScopes []string)
}

// KindOf returns the category of err, or KindOther for an unknown error.
func KindOf(err error) ErrorKind {
	kind, _ := failureOf(err)
	return kind
}

// MissingScopes are the scopes err says the login lacks.
func MissingScopes(err error) []string {
	_, scopes := failureOf(err)
	return scopes
}

func failureOf(err error) (ErrorKind, []string) {
	var f Failure
	if !errors.As(err, &f) {
		return KindOther, nil
	}
	kind, scopes := f.LarkCLIFailure()
	return ErrorKind(kind), scopes
}

// Error is a failure without the CLI's output, which can hold message bodies, account data or tokens.
type Error struct {
	kind   ErrorKind
	scopes []string
	cause  error
}

func NewError(kind ErrorKind, scopes []string, cause error) *Error {
	return &Error{kind: kind, scopes: scopes, cause: cause}
}

func (e *Error) LarkCLIFailure() (string, []string) { return string(e.kind), e.scopes }
func (e *Error) Unwrap() error                      { return e.cause }

func (e *Error) Error() string {
	text := "lark-cli: " + strings.ReplaceAll(string(e.kind), "_", " ")
	if len(e.scopes) > 0 {
		scopes := append([]string(nil), e.scopes...)
		sort.Strings(scopes)
		text += ": " + strings.Join(scopes, ", ")
	}
	return text
}
