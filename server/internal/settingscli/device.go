package settingscli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hubclient"
)

const (
	devicePrefsPath     = "/api/v1/settings/device-prefs"
	accountLanguagePath = "/api/v1/settings/account-language"
	readSettingsPath    = "/api/v1/read-settings"
	devicePrefsLimit    = 1 << 20
)

func deviceSettings(ctx context.Context, args []string, out io.Writer) (result error) {
	usage := clitext.Named(`usage: personad settings device ls [query] [--json]
       personad settings device get <key> --target <id> [--json]
       personad settings device set <key> <value> --target <id> [--apply] [--json]
       personad settings device reset <key> --target <id> [--apply] [--json]
Commands default to the local hub; pass --hub URL --token-file PATH for another hub.
Changes are previews unless you pass --apply. Protected and gesture-only settings refuse direct writes.`)
	bad := clitext.UsageError(usage)
	if len(args) == 0 {
		return bad
	}
	op := args[0]
	if clitext.IsHelpArg(op) {
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	write := op == "set" || op == "reset"
	f := flag.NewFlagSet("device-"+op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	hub := f.String("hub", "", "")
	file := f.String("token-file", "", "")
	target := f.String("target", "", "")
	machine := f.Bool("json", false, "")
	var apply bool
	if write {
		f.BoolVar(&apply, "apply", false, "")
	}
	var pos, literal []string
	rest := args[1:]
	if i := slices.Index(rest, "--"); i >= 0 {
		literal, rest = rest[i+1:], rest[:i]
	}
	for len(rest) > 0 {
		arg := rest[0]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos = append(pos, arg)
			rest = rest[1:]
			continue
		}
		if err := f.Parse(rest); errors.Is(err, flag.ErrHelp) {
			_, err = fmt.Fprintln(out, usage)
			return err
		} else if err != nil {
			return bad
		}
		rest = f.Args()
	}
	pos = append(pos, literal...)
	if *machine {
		defer func() {
			if result != nil {
				_ = json.NewEncoder(out).Encode(map[string]string{"error": result.Error()})
			}
		}()
	}
	switch op {
	case "ls":
		if len(pos) > 1 {
			return bad
		}
	case "get", "reset":
		if len(pos) != 1 || *target == "" {
			return bad
		}
	case "set":
		if len(pos) != 2 || *target == "" {
			return bad
		}
	default:
		return bad
	}
	if op != "ls" {
		if len(*target) != 24 {
			return errors.New("invalid --target id: expected 24 hex characters from device ls")
		}
		if _, err := hex.DecodeString(*target); err != nil {
			return errors.New("invalid --target id: expected 24 hex characters from device ls")
		}
	}
	if op != "ls" {
		key := devicewire.DevicePrefKey(strings.TrimSpace(pos[0]))
		opt, ok := devicewire.LookupDevicePrefOption(key)
		if !ok {
			return errors.New("unknown device preference key, check settings device ls")
		}
		if write && opt.Protected {
			return ErrProtected
		}
		if write && opt.Gesture {
			return errors.New("user_gesture_required: this preference must be changed directly on the device")
		}
		if op == "set" {
			val := devicewire.DevicePrefValue(strings.TrimSpace(pos[1]))
			if !slices.Contains(opt.Values, val) {
				return fmt.Errorf("invalid value %q for %s (allowed: %v)", pos[1], key, opt.Values)
			}
		}
	}

	client, err := settingsClient(*hub, *file)
	if err != nil {
		return err
	}
	if op == "ls" {
		var q url.Values
		if len(pos) == 1 && strings.TrimSpace(pos[0]) != "" {
			q = url.Values{"query": {strings.TrimSpace(pos[0])}}
		}
		var resp struct {
			Settings []devicewire.DevicePrefOption    `json:"settings"`
			Targets  []assistantwire.DevicePrefTarget `json:"targets"`
		}
		if _, err := client.JSON(ctx, http.MethodGet, devicePrefsPath, q, devicePrefsLimit, &resp); err != nil {
			return err
		}
		if *machine {
			return json.NewEncoder(out).Encode(resp)
		}
		if _, err := fmt.Fprintln(out, "[Targets]"); err != nil {
			return err
		}
		if len(resp.Targets) == 0 {
			if _, err := fmt.Fprintln(out, "(no connected browser or desktop targets)"); err != nil {
				return err
			}
		} else {
			for _, t := range resp.Targets {
				label := string(t.Kind)
				if t.Name != "" {
					label += " " + t.Name
				}
				if _, err := fmt.Fprintf(out, "%s (%s)\n", clitext.Inert(string(t.ID)), clitext.Inert(label)); err != nil {
					return err
				}
			}
		}
		if _, err := fmt.Fprintln(out, "[Settings]"); err != nil {
			return err
		}
		for _, opt := range resp.Settings {
			mode := "editable"
			if opt.Gesture {
				mode = "user_gesture_required"
			} else if opt.Protected {
				mode = "protected (read-only)"
			}
			if _, err := fmt.Fprintf(out, "%s = %v (%s)\n", clitext.Inert(string(opt.Key)), opt.Values, mode); err != nil {
				return err
			}
		}
		return nil
	}

	key := devicewire.DevicePrefKey(strings.TrimSpace(pos[0]))
	targetID := devicewire.DevicePrefTargetID(*target)
	before, err := postDevicePref(ctx, client, map[string]any{
		"action": "get",
		"target": targetID,
		"key":    key,
	})
	if err != nil {
		return err
	}
	if op == "get" {
		if before.Status != devicewire.DevicePrefStatusOk {
			return fmt.Errorf("device preference get failed: %s", before.Status)
		}
		if *machine {
			return json.NewEncoder(out).Encode(map[string]any{
				"key": key, "target": targetID, "value": before.Value, "default": before.Default, "status": before.Status,
			})
		}
		_, err = fmt.Fprintf(out, "%s = %q (default %q)\n", clitext.Inert(string(key)), clitext.Inert(string(before.Value)), clitext.Inert(string(before.Default)))
		return err
	}
	if before.Status != devicewire.DevicePrefStatusOk {
		return fmt.Errorf("cannot read current device preference: %s", before.Status)
	}
	desired := before.Default
	if op == "set" {
		desired = devicewire.DevicePrefValue(strings.TrimSpace(pos[1]))
	}
	payload := map[string]any{
		"action": op,
		"target": targetID,
		"key":    key,
		"before": before.Value,
		"value":  desired,
	}
	if apply && before.Value != desired {
		saved, err := postDevicePref(ctx, client, payload)
		if err != nil {
			return err
		}
		if saved.Status != devicewire.DevicePrefStatusOk {
			return fmt.Errorf("device preference %s failed: %s", op, saved.Status)
		}
		if saved.Value != desired {
			return fmt.Errorf("read-back mismatch: expected %q, got %q", desired, saved.Value)
		}
		// Perform an explicit second read-back to confirm durable persistence on the target.
		verified, err := postDevicePref(ctx, client, map[string]any{
			"action": "get",
			"target": targetID,
			"key":    key,
		})
		if err != nil {
			return fmt.Errorf("write succeeded but read-back failed: %w", err)
		}
		if verified.Status != devicewire.DevicePrefStatusOk || verified.Value != desired {
			return fmt.Errorf("read-back unconfirmed: status=%s value=%q", verified.Status, verified.Value)
		}
	}
	if *machine {
		return json.NewEncoder(out).Encode(map[string]any{
			"key": key, "target": targetID, "before": before.Value, "after": desired, "applied": apply,
		})
	}
	state := "preview"
	if apply {
		state = "applied"
	}
	_, err = fmt.Fprintf(out, "%s %s on %s: %q -> %q\n", state, clitext.Inert(string(key)), clitext.Inert(string(targetID)), clitext.Inert(string(before.Value)), clitext.Inert(string(desired)))
	return err
}

func postDevicePref(ctx context.Context, client *hubclient.Client, body map[string]any) (assistantwire.DevicePrefReply, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return assistantwire.DevicePrefReply{}, err
	}
	var reply assistantwire.DevicePrefReply
	if err := client.WriteJSON(ctx, http.MethodPost, devicePrefsPath, nil, raw, devicePrefsLimit, &reply); err != nil {
		return assistantwire.DevicePrefReply{}, err
	}
	return reply, nil
}

func hubSettingCommand(ctx context.Context, client *hubclient.Client, op, key, raw string, apply, machine bool, out io.Writer) (bool, error) {
	switch key {
	case "account.language", "account_language", "account-language":
		var current struct {
			Locale     string `json:"locale"`
			Configured bool   `json:"configured"`
		}
		if _, err := client.JSON(ctx, http.MethodGet, accountLanguagePath, nil, 4096, &current); err != nil {
			return true, err
		}
		if op == "get" {
			if machine {
				return true, json.NewEncoder(out).Encode(map[string]any{"key": "account.language", "value": current.Locale, "configured": current.Configured, "access": "editable"})
			}
			_, err := fmt.Fprintf(out, "account.language = %q (editable)\n", clitext.Inert(current.Locale))
			return true, err
		}
		if op != "set" {
			return true, errors.New("use set for account.language")
		}
		next := strings.TrimSpace(raw)
		if next != "en" && next != "zh-Hans" && next != "ja" {
			return true, errors.New(`account.language must be "en", "zh-Hans", or "ja"`)
		}
		payload, _ := json.Marshal(map[string]string{"locale": next})
		if apply && (!current.Configured || current.Locale != next) {
			var saved struct {
				Locale string `json:"locale"`
			}
			if err := client.PutJSON(ctx, accountLanguagePath, payload, 4096, &saved); err != nil {
				return true, err
			}
			if saved.Locale != next {
				return true, errors.New("read-back mismatch: account.language change unconfirmed")
			}
		}
		if machine {
			return true, json.NewEncoder(out).Encode(map[string]any{"key": "account.language", "before": current.Locale, "after": next, "applied": apply})
		}
		state := "preview"
		if apply {
			state = "applied"
		}
		_, err := fmt.Fprintf(out, "%s account.language: %q -> %q\n%s\n", state, clitext.Inert(current.Locale), clitext.Inert(next), payload)
		return true, err

	case "sessions.manual_read", "manual_read":
		var current struct {
			Manual bool `json:"manual"`
		}
		if _, err := client.JSON(ctx, http.MethodGet, readSettingsPath, nil, 4096, &current); err != nil {
			return true, err
		}
		if op == "get" {
			if machine {
				return true, json.NewEncoder(out).Encode(map[string]any{"key": "sessions.manual_read", "value": current.Manual, "access": "editable"})
			}
			_, err := fmt.Fprintf(out, "sessions.manual_read = %v (editable)\n", current.Manual)
			return true, err
		}
		var next bool
		switch op {
		case "enable":
			next = true
		case "disable":
			next = false
		case "set":
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "true", "on", "1":
				next = true
			case "false", "off", "0":
				next = false
			default:
				return true, errors.New("expected on or off for sessions.manual_read")
			}
		default:
			return true, errors.New("use set, enable, or disable for sessions.manual_read")
		}
		payload, _ := json.Marshal(map[string]bool{"manual": next})
		if apply && current.Manual != next {
			var saved struct {
				Manual bool `json:"manual"`
			}
			if err := client.PutJSON(ctx, readSettingsPath, payload, 4096, &saved); err != nil {
				return true, err
			}
			if saved.Manual != next {
				return true, errors.New("read-back mismatch: sessions.manual_read change unconfirmed")
			}
		}
		if machine {
			return true, json.NewEncoder(out).Encode(map[string]any{"key": "sessions.manual_read", "before": current.Manual, "after": next, "applied": apply})
		}
		state := "preview"
		if apply {
			state = "applied"
		}
		_, err := fmt.Fprintf(out, "%s sessions.manual_read: %v -> %v\n%s\n", state, current.Manual, next, payload)
		return true, err
	}
	return false, nil
}
