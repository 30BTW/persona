# go-colorful without `hexcolor.go`

A copy of [github.com/lucasb-eyer/go-colorful](https://github.com/lucasb-eyer/go-colorful) **v1.4.0** (MIT, `LICENSE`),
used by `server/go.mod` through a `replace` directive.

## Why a copy

The node renders terminal output for mobile clients with `github.com/charmbracelet/x/vt`
(`server/internal/herdrcore/observe_screen.go`), which imports this package through `github.com/charmbracelet/x/ansi`.
Upstream's `hexcolor.go` gives its `HexColor` type `sql.Scanner` and `driver.Valuer` methods, so it imports
`database/sql/driver`. The device program must link no database driver code
(`TestPersonaNodeDoesNotLinkTheHubOrTheManager` in `server/cmd/persona-node/main_test.go`), and nothing Persona links uses
`HexColor`: the terminal packages use `Color`, `Hex` and `MakeColor`.

## What differs from upstream

Only `hexcolor.go` is left out (with upstream's tests, README, changelog and docs). Every other `.go` file and `go.mod`
are upstream v1.4.0 byte for byte.

## When to remove it

Drop this directory and the `replace` line in `server/go.mod` once an upstream release no longer imports
`database/sql/driver` from the package itself (for example, when the `Scan` / `Value` methods move to a subpackage), or
once nothing the server links depends on go-colorful. Check with
`cd server/cmd/persona-node && go list -deps . | grep database/sql`, which must print nothing.

To update the copy to a newer upstream release instead, copy that release's files the same way and update the version
above and in `THIRD_PARTY_NOTICES.md`.
