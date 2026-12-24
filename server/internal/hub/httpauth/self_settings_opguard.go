package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// OpGuardSetting adds agents.op_guard: whether the sessions Persona starts on a machine get the 1Password CLI guard
// (the manager's devices/op_guard.go, #25340). canonical is the id of the machine an id stands for now (another entry
// may have absorbed the one a caller saved), or the id itself; call asks the manager that has machine mid.
func OpGuardSetting(
	userLang func() i18n.Lang,
	machines func() []proto.Machine,
	canonical func(id string) string,
	call func(ctx context.Context, mid, method, path string, body, out any) error,
	add func(key, title, about, value string, get func(context.Context) (string, error), set func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)),
) {
	word := map[bool]string{true: "on", false: "off"}
	path := func(mid string) string { return "/api/v1/machines/" + mid + "/op-guard" }
	read := func(ctx context.Context, mid string) (bool, error) {
		var st struct {
			On bool `json:"on"`
		}
		if err := call(ctx, mid, http.MethodGet, path(mid), nil, &st); err != nil {
			return false, fmt.Errorf("read the 1Password CLI guard: %w", err)
		}
		return st.On, nil
	}
	get := func(ctx context.Context) (string, error) {
		var b strings.Builder
		for _, m := range machines() {
			state := "unknown (its manager did not answer)"
			if m.OS == "windows" { // no layer of the guard exists there (node/secgate/op_guard.go)
				state = "not available on Windows (nothing keeps Agents from running op there)"
			} else if on, err := read(ctx, m.ID); err == nil && !on {
				state = "off (Agents may run op; 1Password asks for approval on that computer)"
			} else if err == nil {
				state = "on (op is refused in the sessions Persona starts)"
				if m.OS == "linux" {
					state = "on (the environment and the op shim keep op from prompting in the sessions Persona starts; " +
						"the Bash check before a command runs is only on macOS)"
				}
			}
			fmt.Fprintf(&b, "%s (%s): %s\n", m.ID, m.Name, state)
		}
		if b.Len() == 0 {
			return "No machines.", nil
		}
		return b.String(), nil
	}
	set := func(ctx context.Context, v json.RawMessage) (string, func(context.Context) (string, error), error) {
		var a struct {
			Machine string `json:"machine"`
			On      *bool  `json:"on"`
		}
		if err := json.Unmarshal(v, &a); err != nil || a.On == nil {
			return "", nil, errors.New(`value must be {"machine", "on"}`)
		}
		list, id := machines(), canonical(strings.TrimSpace(a.Machine))
		i := slices.IndexFunc(list, func(m proto.Machine) bool { return m.ID == id })
		if i < 0 {
			return "", nil, fmt.Errorf("no machine %q", a.Machine)
		}
		if list[i].OS == "windows" {
			return "", nil, fmt.Errorf("%s runs Windows, where Persona has no 1Password CLI guard to turn on or off", id)
		}
		on := *a.On
		if now, err := read(ctx, id); err != nil {
			return "", nil, err
		} else if now == on {
			return fmt.Sprintf("The 1Password CLI guard is already %s on %s.", word[on], id), nil, nil
		}
		apply := func(ctx context.Context) (string, error) {
			if err := call(ctx, id, http.MethodPut, path(id), map[string]any{"on": on}, nil); err != nil {
				return "", err
			}
			return fmt.Sprintf("Turned the 1Password CLI guard %s on %s. New sessions follow it; a running "+
				"session's op shim and Claude Code's check follow it at once.", word[on], id), nil
		}
		key := map[bool]string{true: "hub-self_settings_opguard.turn_on", false: "hub-self_settings_opguard.turn_off"}[on]
		return i18n.T(userLang(), key, i18n.Args{"machine": list[i].Name}), apply, nil
	}
	add("agents.op_guard", i18n.T(userLang(), "hub-self_settings_opguard.title"),
		"per machine, whether the Agent and Assistant sessions Persona starts there are kept from calling the "+
			"1Password CLI (op) themselves: on (the default) keeps an unattended computer from waiting on a desktop "+
			"approval nobody answers; off lets an Agent run op and the owner approve it at the computer. get lists each "+
			"machine's state",
		`{"machine": machine id, "on": true or false}`, get, set)
}
