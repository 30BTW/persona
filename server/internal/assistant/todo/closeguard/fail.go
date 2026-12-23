package closeguard

import "github.com/nwverse/persona/server/internal/domainkit/fail"

// Fail is every failure closeguard returns. The zero Fail is nil; no operation returns it as a failure.
type Fail interface {
	fail.Fail
	closeguardFail()
}

type invalid struct{ fail.Invalids }

func (invalid) closeguardFail() {}

func wrong(parts []fail.Invalid, ok bool, code, part string) []fail.Invalid {
	if ok {
		return parts
	}
	return append(parts, fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))
}

func invalidParts(parts []fail.Invalid) Fail {
	all := fail.NewInvalids(parts[0])
	for _, p := range parts[1:] {
		all = all.With(p)
	}
	return invalid{all}
}
