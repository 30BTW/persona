package approval

// Property tests for durable approval descriptors: canonicalization, credential
// fencing, JSON round-trip stability, NUL-safe replacement scopes and
// concurrent read/round-trip safety.
//
// The credential oracle is the documented allowlist (structural identifier keys
// and "key" only at top level or directly inside prep_options); all other
// secret-named keys fail closed. The JSON oracle checks canonical key order and
// byte-identical re-marshaling rather than comparing against a hand-written
// string.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

var rapidApprovalSafeKeys = []string{
	"subject", "body", "to", "account_id", "path", "enabled", "count", "idempotency_key",
	"session_key", "session_id", "sender_key", "default_sender", "option_key",
}

var rapidApprovalSecretKeys = []string{
	"password", "api_key", "token", "client_secret", "accessKeyId", "authorization", "cookie",
	"x-api-key", "private_key", "connectionString", "session_token",
}

func rapidApprovalValue(t *rapid.T, tag string) any {
	switch rapid.IntRange(0, 3).Draw(t, tag+"_kind") {
	case 0:
		return rapid.StringMatching(`[a-z]{1,6}`).Draw(t, tag+"_str")
	case 1:
		return rapid.IntRange(-5, 100).Draw(t, tag+"_int")
	case 2:
		return rapid.Bool().Draw(t, tag+"_bool")
	default:
		return []any{rapid.StringMatching(`[a-z]{1,4}`).Draw(t, tag+"_item"), rapid.IntRange(0, 9).Draw(t, tag+"_n")}
	}
}

// rapidApprovalArgs builds an argument object and reports whether the documented credential rule
// must reject it. The seven categories span the key rules; deterministic witnesses in each test
// cover every category and rapid.Check draws random values across them for exploration.
func rapidApprovalArgs(t *rapid.T) (raw json.RawMessage, hasSecret bool, category string) {
	obj := map[string]any{}
	switch rapid.IntRange(0, 6).Draw(t, "args_category") {
	case 0:
		if rapid.Bool().Draw(t, "whitespace") {
			return json.RawMessage("  \n\t"), false, "empty"
		}
		return nil, false, "empty"
	case 1:
		allow := rapid.SampledFrom([]string{"idempotency_key", "session_key", "session_id", "sender_key", "default_sender", "option_key"}).Draw(t, "allow_key")
		obj[allow] = rapidApprovalValue(t, "allow")
		obj["subject"] = rapidApprovalValue(t, "subject")
		category = "safe_allowlist"
	case 2:
		key := rapid.SampledFrom(rapidApprovalSecretKeys).Draw(t, "secret_key")
		obj[key] = rapidApprovalValue(t, "secret")
		obj["subject"] = rapidApprovalValue(t, "subject")
		hasSecret = true
		category = "secret_top"
	case 3:
		key := rapid.SampledFrom(rapidApprovalSecretKeys).Draw(t, "secret_key")
		obj["nested"] = map[string]any{key: rapidApprovalValue(t, "secret")}
		hasSecret = true
		category = "secret_nested"
	case 4:
		obj["key"] = rapidApprovalValue(t, "key")
		obj["subject"] = rapidApprovalValue(t, "subject")
		category = "key_top"
	case 5:
		obj["nested"] = map[string]any{"key": rapidApprovalValue(t, "key")}
		hasSecret = true
		category = "key_nested"
	default:
		obj["prep_options"] = map[string]any{"key": rapidApprovalValue(t, "key")}
		category = "key_prep_options"
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal generated args: %v", err)
	}
	return raw, hasSecret, category
}

// rapidApprovalMeta builds a meta value, whether it must be refused as a credential, or whether
// it cannot be marshaled at all.
func rapidApprovalMeta(t *rapid.T) (meta any, hasSecret, marshalErr bool, category string) {
	switch rapid.IntRange(0, 6).Draw(t, "meta_category") {
	case 0:
		return nil, false, false, "nil"
	case 1:
		return map[string]any{"connector_id": "mail", "confirm_each": false}, false, false, "safe"
	case 2:
		return map[string]any{"password": "x"}, true, false, "secret_top"
	case 3:
		return map[string]any{"nested": map[string]any{"key": "x"}}, true, false, "key_nested"
	case 4:
		return map[string]any{"prep_options": map[string]any{"key": "x"}}, false, false, "key_prep_options"
	case 5:
		return map[string]any{"idempotency_key": "x"}, false, false, "allowlist"
	default:
		return map[string]any{"bad": func() {}}, false, true, "marshal_error"
	}
}

func rapidApprovalBaseArgs() json.RawMessage {
	return json.RawMessage(`{"subject":"Hi","to":[{"email":"someone@example.com"}],"account_id":"acc1"}`)
}

type rapidApprovalTB interface {
	Helper()
	Fatalf(string, ...any)
	Fatal(...any)
}

func rapidApprovalBaseDurable(t rapidApprovalTB) Durable {
	t.Helper()
	d, err := NewDurable(FamilyExtConnector, "mail_send", rapidApprovalBaseArgs())
	if err != nil {
		t.Fatalf("NewDurable: %v", err)
	}
	d, err = d.WithMeta(map[string]any{"connector_id": "mail"})
	if err != nil {
		t.Fatalf("WithMeta: %v", err)
	}
	created := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)
	return d.WithOrigin("mac", "s1").
		WithPolicy(proto.DecisionOutward, true, false).
		WithOccurrence("ix_123", created, created.Add(time.Hour)).
		WithIdempotencyToken("prep:ix_123").
		WithOutcomeText("mac\x00s1\x00setting", "denied", "unanswered")
}

type rapidApprovalRoundTripCase struct {
	family, tool string
	args         json.RawMessage
	hasSecret    bool
	argsCategory string

	meta        any
	metaSecret  bool
	metaMarshal bool
	metaCat     string

	zoneOffset  int
	ttlHours    int
	machine     string
	session     string
	class       proto.DecisionClass
	private     bool
	redacted    bool
	ix          string
	token       string
	replacement string
	denied      string
	unanswered  string
}

func rapidRunApprovalRoundTrip(tb rapidApprovalTB, c rapidApprovalRoundTripCase, hits map[string]int) {
	tb.Helper()
	if hits != nil {
		hits["args_"+c.argsCategory]++
	}
	d, err := NewDurable(c.family, c.tool, c.args)
	if c.hasSecret {
		if !errors.Is(err, ErrContainsCredentials) {
			tb.Fatalf("NewDurable(args=%s) err = %v, want ErrContainsCredentials", c.args, err)
		}
		if d.Version() != 0 || d.Family() != "" || d.ToolName() != "" || len(d.CanonicalArgs()) != 0 || d.Validate() == nil {
			tb.Fatalf("rejected args returned a usable Durable: %+v", d)
		}
		if hits != nil {
			hits["args_credential_rejected"]++
		}
		return
	}
	if err != nil {
		tb.Fatalf("NewDurable(%q, %q, %s): %v", c.family, c.tool, c.args, err)
	}
	if err := d.Validate(); err != nil {
		tb.Fatalf("Validate: %v", err)
	}
	if d.Family() != strings.TrimSpace(c.family) || d.ToolName() != strings.TrimSpace(c.tool) ||
		d.Version() != DurableVersion {
		tb.Fatalf("identity fields not trimmed/versioned: %+v", d)
	}
	wantArgs := c.args
	if len(bytes.TrimSpace(c.args)) == 0 {
		wantArgs = json.RawMessage(`{}`)
		if hits != nil {
			hits["empty_args_defaulted"]++
		}
	}
	identityCanonical, err := proto.CanonicalJSON(wantArgs)
	if err != nil {
		tb.Fatalf("CanonicalJSON(%s): %v", wantArgs, err)
	}
	executionArgs := d.CanonicalArgs()
	recanonical, err := proto.CanonicalJSON(executionArgs)
	if err != nil || !bytes.Equal(recanonical, identityCanonical) {
		tb.Fatalf("execution args do not preserve canonical identity: %s (err %v)", recanonical, err)
	}
	if ContainsCredential(executionArgs) {
		tb.Fatalf("safe args flagged as credential: %s", executionArgs)
	}

	if hits != nil {
		hits["meta_"+c.metaCat]++
	}
	var identityMeta json.RawMessage
	switch {
	case c.metaMarshal:
		if _, err := d.WithMeta(c.meta); !errors.Is(err, ErrInvalidDurable) {
			tb.Fatalf("WithMeta(unmarshalable) err = %v, want ErrInvalidDurable", err)
		}
		if hits != nil {
			hits["meta_marshal_rejected"]++
		}
	case c.metaSecret:
		if _, err := d.WithMeta(c.meta); !errors.Is(err, ErrContainsCredentials) {
			tb.Fatalf("WithMeta(secret) err = %v, want ErrContainsCredentials", err)
		}
		if hits != nil {
			hits["meta_credential_rejected"]++
		}
	default:
		d, err = d.WithMeta(c.meta)
		if err != nil {
			tb.Fatalf("WithMeta(%s): %v", c.metaCat, err)
		}
		if c.meta == nil {
			if len(d.Meta()) != 0 {
				tb.Fatalf("WithMeta(nil) left meta %s", d.Meta())
			}
		} else {
			canonMeta, err := proto.CanonicalJSON(d.Meta())
			if err != nil {
				tb.Fatalf("canonicalize execution meta %s: %v", d.Meta(), err)
			}
			wantMeta, err := proto.CanonicalJSON(mustMarshalRapidMeta(tb, c.meta))
			if err != nil || !bytes.Equal(canonMeta, wantMeta) {
				tb.Fatalf("execution meta does not preserve canonical identity: %s (err %v)", canonMeta, err)
			}
			identityMeta = wantMeta
			if ContainsCredential(d.Meta()) {
				tb.Fatalf("safe meta flagged as credential: %s", d.Meta())
			}
		}
	}

	zone := time.FixedZone("zone", c.zoneOffset*3600)
	created := time.Date(2026, 12, 3, 6, 0, 0, 0, zone)
	expires := created.Add(time.Duration(c.ttlHours) * time.Hour)
	d = d.WithOrigin(c.machine, c.session).
		WithPolicy(c.class, c.private, c.redacted).
		WithOccurrence(c.ix, created, expires).
		WithIdempotencyToken(c.token).
		WithOutcomeText(c.replacement, c.denied, c.unanswered)
	if !d.CreatedAt().Equal(created.UTC()) || !d.ExpiresAt().Equal(expires.UTC()) ||
		d.CreatedAt().Location() != time.UTC || d.ExpiresAt().Location() != time.UTC {
		tb.Fatalf("times not normalized to UTC: created %v expires %v", d.CreatedAt(), d.ExpiresAt())
	}
	if d.IdempotencyToken() != strings.TrimSpace(c.token) {
		tb.Fatalf("idempotency token = %q, want %q", d.IdempotencyToken(), strings.TrimSpace(c.token))
	}
	if d.MachineID() != c.machine || d.SessionID() != c.session || d.DecisionClass() != c.class ||
		d.Private() != c.private || d.Redacted() != c.redacted || d.InteractionID() != c.ix ||
		d.Replacement() != c.replacement || d.Denied() != c.denied || d.Unanswered() != c.unanswered {
		tb.Fatalf("stamped fields mismatch: %+v", d)
	}

	// Returned slices are clones: mutating them cannot change the descriptor.
	canonical := d.CanonicalArgs()
	argsClone := d.CanonicalArgs()
	if len(argsClone) > 0 {
		argsClone[0] = 'X'
	}
	metaClone := d.Meta()
	if len(metaClone) > 0 {
		metaClone[0] = 'X'
	}
	if !bytes.Equal(d.CanonicalArgs(), canonical) {
		tb.Fatal("CanonicalArgs shares its backing array with the descriptor")
	}
	if d.Meta() != nil && len(d.Meta()) > 0 && d.Meta()[0] == 'X' {
		tb.Fatal("Meta shares its backing array with the descriptor")
	}

	raw, err := json.Marshal(d)
	if err != nil {
		tb.Fatalf("MarshalJSON: %v", err)
	}
	if bytes.Contains(raw, []byte(`\u0000`)) {
		tb.Fatalf("MarshalJSON emitted a NUL escape: %s", raw)
	}
	var stored durableWire
	if err := json.Unmarshal(raw, &stored); err != nil {
		tb.Fatalf("decode stored wire: %v", err)
	}
	if !bytes.Equal(stored.CanonicalArgs, identityCanonical) {
		tb.Fatalf("stored canonical args changed: %s, want %s", stored.CanonicalArgs, identityCanonical)
	}
	if !bytes.Equal(stored.Meta, identityMeta) {
		tb.Fatalf("stored canonical meta changed: %s, want %s", stored.Meta, identityMeta)
	}
	hasNUL := strings.ContainsRune(c.replacement, '\x00')
	if bytes.Contains(raw, []byte(`"replacement_parts"`)) != hasNUL {
		tb.Fatalf("replacement_parts presence = %t, want %t in %s", !hasNUL, hasNUL, raw)
	}
	if hits != nil {
		if hasNUL {
			hits["replacement_nul_parts"]++
		} else if c.replacement == "" {
			hits["replacement_empty"]++
		} else {
			hits["replacement_plain"]++
		}
	}

	var got Durable
	if err := json.Unmarshal(raw, &got); err != nil {
		tb.Fatalf("UnmarshalJSON(%s): %v", raw, err)
	}
	if !reflect.DeepEqual(got, d) {
		tb.Fatalf("round-trip mismatch:\n got %+v\nwant %+v", got, d)
	}
	raw2, err := json.Marshal(got)
	if err != nil {
		tb.Fatalf("re-MarshalJSON: %v", err)
	}
	if !bytes.Equal(raw, raw2) {
		tb.Fatalf("marshal is not stable:\n first %s\nsecond %s", raw, raw2)
	}
	if err := got.Validate(); err != nil {
		tb.Fatalf("round-tripped Validate: %v", err)
	}
}

func TestRapidApprovalDurableRoundTrip(t *testing.T) {
	base := rapidApprovalRoundTripCase{
		family: FamilyExtConnector, tool: "mail_send", args: rapidApprovalBaseArgs(),
		argsCategory: "safe_allowlist", meta: nil, metaCat: "nil",
		zoneOffset: 1, ttlHours: 2, machine: "mac", session: "s1",
		class: proto.DecisionOutward, ix: "ix_1", token: "prep:ix_1",
		replacement: "scope", denied: "denied", unanswered: "unanswered",
	}
	empty := base
	empty.args, empty.argsCategory = nil, "empty"
	safe := base
	safe.family, safe.tool = " "+FamilyAssistantSetting+" ", " repo_add "
	safe.args = json.RawMessage(`{"idempotency_key":"k","subject":"Hi"}`)
	safe.meta, safe.metaCat = map[string]any{"connector_id": "mail"}, "safe"
	safe.replacement = ""
	secretTop := base
	secretTop.args, secretTop.hasSecret, secretTop.argsCategory = json.RawMessage(`{"password":"x"}`), true, "secret_top"
	secretNested := base
	secretNested.args, secretNested.hasSecret, secretNested.argsCategory = json.RawMessage(`{"nested":{"api_key":"x"}}`), true, "secret_nested"
	keyTop := base
	keyTop.args, keyTop.argsCategory = json.RawMessage(`{"key":"top","subject":"Hi"}`), "key_top"
	keyTop.meta, keyTop.metaSecret, keyTop.metaCat = map[string]any{"password": "x"}, true, "secret_top"
	keyTop.replacement = "a\x00b"
	keyNested := base
	keyNested.args, keyNested.hasSecret, keyNested.argsCategory = json.RawMessage(`{"nested":{"key":"x"}}`), true, "key_nested"
	prepKey := base
	prepKey.args, prepKey.argsCategory = json.RawMessage(`{"prep_options":{"key":"x"}}`), "key_prep_options"
	prepKey.meta, prepKey.metaSecret, prepKey.metaCat = map[string]any{"nested": map[string]any{"key": "x"}}, true, "key_nested"
	metaPrepKey := base
	metaPrepKey.meta, metaPrepKey.metaCat = map[string]any{"prep_options": map[string]any{"key": "x"}}, "key_prep_options"
	metaAllow := base
	metaAllow.meta, metaAllow.metaCat = map[string]any{"idempotency_key": "x"}, "allowlist"
	metaErr := base
	metaErr.meta, metaErr.metaMarshal, metaErr.metaCat = map[string]any{"bad": func() {}}, true, "marshal_error"

	hits := map[string]int{}
	for _, witness := range []rapidApprovalRoundTripCase{
		empty, safe, secretTop, secretNested, keyTop, keyNested, prepKey, metaPrepKey, metaAllow, metaErr,
	} {
		rapidRunApprovalRoundTrip(t, witness, hits)
	}

	rapid.Check(t, func(t *rapid.T) {
		args, hasSecret, argsCategory := rapidApprovalArgs(t)
		family := rapid.SampledFrom([]string{FamilyExtConnector, FamilyAssistantSetting, FamilyHubSetting}).Draw(t, "family")
		tool := rapid.SampledFrom([]string{"mail_send", "repo_add", "setting_set"}).Draw(t, "tool")
		if rapid.Bool().Draw(t, "pad_names") {
			family = "  " + family + " "
			tool = "\t" + tool + " "
		}
		meta, metaSecret, metaErr, metaCategory := rapidApprovalMeta(t)
		rapidRunApprovalRoundTrip(t, rapidApprovalRoundTripCase{
			family: family, tool: tool, args: args, hasSecret: hasSecret, argsCategory: argsCategory,
			meta: meta, metaSecret: metaSecret, metaMarshal: metaErr, metaCat: metaCategory,
			zoneOffset: rapid.IntRange(-12, 12).Draw(t, "zone"),
			ttlHours:   rapid.IntRange(1, 48).Draw(t, "ttl_hours"),
			machine:    rapid.SampledFrom([]string{"", "mac", "box-2"}).Draw(t, "machine"),
			session:    rapid.SampledFrom([]string{"", "s1", "s-2"}).Draw(t, "session"),
			class: rapid.SampledFrom([]proto.DecisionClass{
				"", proto.DecisionDirection, proto.DecisionOwnerKnows, proto.DecisionOutward,
				proto.DecisionMoney, proto.DecisionIrreversible, proto.DecisionInPerson,
			}).Draw(t, "class"),
			private:  rapid.Bool().Draw(t, "private"),
			redacted: rapid.Bool().Draw(t, "redacted"),
			ix:       rapid.SampledFrom([]string{"", "ix_1", "ix_2"}).Draw(t, "interaction"),
			token:    rapid.SampledFrom([]string{"", "prep:ix_1", "  prep:ix_2  "}).Draw(t, "token"),
			replacement: rapid.SampledFrom([]string{
				"", "scope", "mac\x00s1\x00setting\x00assistant.notes", "\x00", "a\x00\x00b",
			}).Draw(t, "replacement"),
			denied:     rapid.SampledFrom([]string{"", "denied text"}).Draw(t, "denied"),
			unanswered: rapid.SampledFrom([]string{"", "unanswered text"}).Draw(t, "unanswered"),
		}, nil)
	})
	for _, key := range []string{
		"args_empty", "args_safe_allowlist", "args_secret_top", "args_secret_nested", "args_key_top",
		"args_key_nested", "args_key_prep_options", "args_credential_rejected", "empty_args_defaulted",
		"meta_nil", "meta_safe", "meta_secret_top", "meta_key_nested", "meta_key_prep_options",
		"meta_allowlist", "meta_marshal_rejected", "meta_credential_rejected",
		"replacement_plain", "replacement_empty", "replacement_nul_parts",
	} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckMalformedCategory(tb rapidApprovalTB, raw []byte, category int, hits map[string]int) {
	tb.Helper()
	wire := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &wire); err != nil {
		tb.Fatalf("unmarshal base: %v", err)
	}
	var mutate func()
	var want error
	switch category {
	case 0:
		mutate = func() {} // trailing JSON appended below
		want = ErrInvalidDurable
	case 1:
		mutate = func() { wire["unknown_field"] = json.RawMessage(`1`) }
		want = ErrInvalidDurable
	case 2:
		mutate = func() { wire["version"] = json.RawMessage(`2`) }
		want = ErrUnsupportedVersion
	case 3:
		mutate = func() { delete(wire, "family") }
		want = ErrInvalidDurable
	case 4:
		mutate = func() { delete(wire, "canonical_args") }
		want = ErrInvalidDurable
	case 5:
		mutate = func() { wire["canonical_args"] = json.RawMessage(`{"password":"x"}`) }
		want = ErrContainsCredentials
	default:
		mutate = func() { wire["meta"] = json.RawMessage(`{"token":"x"}`) }
		want = ErrContainsCredentials
	}
	mutate()
	data, err := json.Marshal(wire)
	if err != nil {
		tb.Fatalf("marshal mutated wire: %v", err)
	}
	var got Durable
	if category == 0 {
		// json.Unmarshal pre-validates the whole buffer; call UnmarshalJSON directly to exercise its own
		// trailing-JSON guard.
		err = got.UnmarshalJSON(append(data, []byte(`{}`)...))
	} else {
		err = json.Unmarshal(data, &got)
	}
	if !errors.Is(err, want) {
		tb.Fatalf("category %d: Unmarshal(%s) err = %v, want %v", category, data, err, want)
	}
	if hits != nil {
		hits[fmt.Sprintf("category_%d", category)]++
	}
}

func TestRapidApprovalDurableRejectsMalformed(t *testing.T) {
	base := rapidApprovalBaseDurable(t)
	raw, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal base: %v", err)
	}
	hits := map[string]int{}
	for category := 0; category <= 6; category++ {
		rapidCheckMalformedCategory(t, raw, category, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidCheckMalformedCategory(t, raw, rapid.IntRange(0, 6).Draw(t, "category"), nil)
	})
	for i := 0; i <= 6; i++ {
		if hits[fmt.Sprintf("category_%d", i)] == 0 {
			t.Fatalf("malformed category %d was never exercised by the deterministic witnesses", i)
		}
	}

	// Additional fail-closed cases.
	for name, data := range map[string]string{
		"invalid json":     `{`,
		"empty object":     `{}`,
		"null version":     `{"version":null,"family":"f","tool_name":"t","canonical_args":{}}`,
		"secret in nested": `{"version":1,"family":"f","tool_name":"t","canonical_args":{"a":{"api_key":"x"}}}`,
	} {
		var got Durable
		if err := json.Unmarshal([]byte(data), &got); err == nil {
			t.Fatalf("%s: Unmarshal succeeded: %+v", name, got)
		}
	}
	// json.Unmarshal itself rejects trailing JSON before the custom decoder runs.
	var trailing Durable
	if err := json.Unmarshal(append(append([]byte{}, raw...), []byte(`{}`)...), &trailing); err == nil {
		t.Fatalf("json.Unmarshal accepted trailing JSON: %+v", trailing)
	}
	// Non-canonical args are canonicalized on decode and marshal back stably.
	var got Durable
	nonCanonical := `{"version":1,"family":"f","tool_name":"t","canonical_args":{"b":1,"a":2}}`
	if err := json.Unmarshal([]byte(nonCanonical), &got); err != nil {
		t.Fatalf("Unmarshal non-canonical: %v", err)
	}
	if string(got.CanonicalArgs()) != `{"a":2,"b":1}` {
		t.Fatalf("CanonicalArgs = %s, want sorted keys", got.CanonicalArgs())
	}
	stable, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal canonicalized: %v", err)
	}
	var again Durable
	if err := json.Unmarshal(stable, &again); err != nil {
		t.Fatalf("Unmarshal stable: %v", err)
	}
	stable2, err := json.Marshal(again)
	if err != nil || !bytes.Equal(stable, stable2) {
		t.Fatalf("canonicalization not stable: %s vs %s (err %v)", stable, stable2, err)
	}

	// MarshalJSON validates version, required fields and credentials fail-closed.
	for name, tc := range map[string]struct {
		corrupt func(*Durable)
		want    error
	}{
		"zero version":   {func(d *Durable) { d.version = 0 }, ErrUnsupportedVersion},
		"future version": {func(d *Durable) { d.version = 99 }, ErrUnsupportedVersion},
		"empty family":   {func(d *Durable) { d.family = "  " }, ErrInvalidDurable},
		"empty args":     {func(d *Durable) { d.canonicalArgs = nil }, ErrInvalidDurable},
		"secret args":    {func(d *Durable) { d.canonicalArgs = json.RawMessage(`{"token":"x"}`) }, ErrContainsCredentials},
		"secret meta":    {func(d *Durable) { d.meta = json.RawMessage(`{"nested":{"key":"x"}}`) }, ErrContainsCredentials},
	} {
		d := base
		tc.corrupt(&d)
		if _, err := json.Marshal(d); !errors.Is(err, tc.want) {
			t.Fatalf("%s: MarshalJSON err = %v, want %v", name, err, tc.want)
		}
	}
}

func TestRapidApprovalCredentialDetection(t *testing.T) {
	for _, key := range rapidApprovalSecretKeys {
		for _, payload := range []string{
			fmt.Sprintf(`{%q:"v"}`, key),
			fmt.Sprintf(`{"nested":[{"%s":"v"}]}`, key),
			fmt.Sprintf(`{"prep_options":{"%s":"v"}}`, key),
		} {
			if !ContainsCredential(json.RawMessage(payload)) {
				t.Fatalf("ContainsCredential(%s) = false, want true", payload)
			}
		}
	}
	for _, key := range append(append([]string{}, rapidApprovalSafeKeys...),
		"idempotency_key", "session_key", "session_id", "sender_key", "default_sender", "option_key") {
		for _, payload := range []string{
			fmt.Sprintf(`{%q:"v"}`, key),
			fmt.Sprintf(`{"nested":{"%s":"v"}}`, key),
		} {
			if ContainsCredential(json.RawMessage(payload)) {
				t.Fatalf("ContainsCredential(%s) = true, want false", payload)
			}
		}
	}
	if ContainsCredential(json.RawMessage(`{"key":"v"}`)) {
		t.Fatal("top-level key flagged as credential")
	}
	if ContainsCredential(json.RawMessage(`{"prep_options":{"key":"v"}}`)) {
		t.Fatal("prep_options.key flagged as credential")
	}
	if !ContainsCredential(json.RawMessage(`{"nested":{"key":"v"}}`)) {
		t.Fatal("nested key not flagged as credential")
	}
	if !ContainsCredential(json.RawMessage(`{"prep_options":{"deep":{"key":"v"}}}`)) {
		t.Fatal("deep key under prep_options not flagged as credential")
	}
	if ContainsCredential(nil) || ContainsCredential(json.RawMessage("  ")) {
		t.Fatal("empty payload flagged as credential")
	}
	if !ContainsCredential(json.RawMessage(`{`)) || !ContainsCredential(json.RawMessage(`not json`)) {
		t.Fatal("invalid JSON did not fail closed")
	}

	hits := map[string]int{}
	for _, witness := range []struct {
		raw       json.RawMessage
		hasSecret bool
		category  string
	}{
		{nil, false, "empty"},
		{json.RawMessage(`{"subject":"Hi"}`), false, "safe_allowlist"},
		{json.RawMessage(`{"password":"x"}`), true, "secret_top"},
		{json.RawMessage(`{"nested":{"api_key":"x"}}`), true, "secret_nested"},
		{json.RawMessage(`{"key":"x"}`), false, "key_top"},
		{json.RawMessage(`{"nested":{"key":"x"}}`), true, "key_nested"},
		{json.RawMessage(`{"prep_options":{"key":"x"}}`), false, "key_prep_options"},
	} {
		if got := ContainsCredential(witness.raw); got != witness.hasSecret {
			t.Fatalf("ContainsCredential(%s) = %t, want %t (%s)", witness.raw, got, witness.hasSecret, witness.category)
		}
		hits[witness.category]++
	}
	rapid.Check(t, func(t *rapid.T) {
		args, hasSecret, category := rapidApprovalArgs(t)
		if got := ContainsCredential(args); got != hasSecret {
			t.Fatalf("ContainsCredential(%s) = %t, want %t (%s)", args, got, hasSecret, category)
		}
	})
	for _, key := range []string{"empty", "safe_allowlist", "secret_top", "secret_nested", "key_top",
		"key_nested", "key_prep_options"} {
		if hits[key] == 0 {
			t.Fatalf("credential category %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func TestRapidApprovalDurableConcurrentRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := rapidApprovalBaseDurable(t)
		base = base.WithOutcomeText(
			rapid.SampledFrom([]string{"scope", "a\x00b\x00c"}).Draw(t, "replacement"),
			"denied", "unanswered")
		if rapid.Bool().Draw(t, "no_meta") {
			base, _ = base.WithMeta(nil)
		}
		want, err := json.Marshal(base)
		if err != nil {
			t.Fatalf("marshal base: %v", err)
		}
		baseCanonical := mustCanonical(t, rapidApprovalBaseArgs())
		workers := rapid.IntRange(2, 8).Draw(t, "workers")
		iterations := rapid.IntRange(5, 20).Draw(t, "iterations")
		errCh := make(chan error, workers)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					raw, err := json.Marshal(base)
					if err != nil {
						errCh <- fmt.Errorf("marshal: %w", err)
						return
					}
					if !bytes.Equal(raw, want) {
						errCh <- fmt.Errorf("concurrent marshal differs: %s vs %s", raw, want)
						return
					}
					var got Durable
					if err := json.Unmarshal(raw, &got); err != nil {
						errCh <- fmt.Errorf("unmarshal: %w", err)
						return
					}
					again, err := json.Marshal(got)
					if err != nil || !bytes.Equal(again, want) {
						errCh <- fmt.Errorf("round-trip differs: %s (err %v)", again, err)
						return
					}
					clone := base.CanonicalArgs()
					if len(clone) > 0 {
						clone[0] = 'X'
					}
					if !bytes.Equal(base.CanonicalArgs(), baseCanonical) {
						errCh <- fmt.Errorf("shared args slice mutated")
						return
					}
					if ContainsCredential(base.CanonicalArgs()) {
						errCh <- fmt.Errorf("safe args flagged as credential")
						return
					}
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("worker: %v", err)
		}
	})
}

func mustCanonical(t rapidApprovalTB, raw json.RawMessage) json.RawMessage {
	t.Helper()
	canonical, err := proto.CanonicalJSON(raw)
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	return canonical
}

func mustMarshalRapidMeta(tb rapidApprovalTB, meta any) json.RawMessage {
	tb.Helper()
	raw, err := json.Marshal(meta)
	if err != nil {
		tb.Fatalf("marshal meta: %v", err)
	}
	return raw
}

func TestRapidApprovalAccessorsAndConstructionErrors(t *testing.T) {
	hits := map[string]int{}
	for _, witness := range []struct {
		initial time.Duration
		def     time.Duration
		capped  bool
	}{
		{0, 10 * time.Second, false},
		{15 * time.Second, 10 * time.Second, false},
		{5 * time.Second, 5 * time.Second, false},
		{5 * time.Second, 10 * time.Second, true},
		{1 * time.Second, 20 * time.Second, true},
	} {
		op := Operation{InitialWait: witness.initial}
		want := witness.def
		if witness.initial > 0 && witness.initial < witness.def {
			want = witness.initial
		}
		if got := op.InitialWaitOr(witness.def); got != want {
			t.Fatalf("InitialWaitOr(%v) = %v, want %v (initial %v)", witness.def, got, want, witness.initial)
		}
		if witness.capped {
			hits["initial_wait_capped"]++
		} else {
			hits["initial_wait_default"]++
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		initial := time.Duration(rapid.IntRange(-5, 10).Draw(t, "initial")) * time.Second
		def := time.Duration(rapid.IntRange(0, 20).Draw(t, "def")) * time.Second
		op := Operation{InitialWait: initial}
		want := def
		if initial > 0 && initial < def {
			want = initial
		}
		if got := op.InitialWaitOr(def); got != want {
			t.Fatalf("InitialWaitOr(%v) = %v, want %v (initial %v)", def, got, want, initial)
		}

		base := rapidApprovalBaseDurable(t)
		zone := time.FixedZone("z", 3600*rapid.IntRange(-8, 8).Draw(t, "zone"))
		at := time.Date(2027, 1, 2, 3, 4, 5, 0, zone)
		updated := base.WithExpiresAt(at)
		if !updated.ExpiresAt().Equal(at.UTC()) || updated.ExpiresAt().Location() != time.UTC {
			t.Fatalf("WithExpiresAt = %v, want UTC %v", updated.ExpiresAt(), at.UTC())
		}
		if !base.ExpiresAt().Equal(time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)) {
			t.Fatalf("WithExpiresAt mutated the original: %v", base.ExpiresAt())
		}
		if updated.InteractionID() != base.InteractionID() || updated.Family() != base.Family() ||
			updated.Replacement() != base.Replacement() || updated.Version() != base.Version() {
			t.Fatalf("WithExpiresAt changed other fields: %+v", updated)
		}
	})
	for _, key := range []string{"initial_wait_default", "initial_wait_capped"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
	for name, tc := range map[string]struct {
		family, tool string
		args         json.RawMessage
		want         error
	}{
		"empty family":    {"", "mail_send", rapidApprovalBaseArgs(), ErrInvalidDurable},
		"empty tool":      {FamilyExtConnector, "", rapidApprovalBaseArgs(), ErrInvalidDurable},
		"invalid json":    {FamilyExtConnector, "mail_send", json.RawMessage(`{`), ErrInvalidDurable},
		"multiple values": {FamilyExtConnector, "mail_send", json.RawMessage(`{} {}`), ErrInvalidDurable},
	} {
		if _, err := NewDurable(tc.family, tc.tool, tc.args); !errors.Is(err, tc.want) {
			t.Fatalf("%s: NewDurable err = %v, want %v", name, err, tc.want)
		}
	}
	var zero Durable
	if _, err := json.Marshal(zero); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("zero Durable MarshalJSON err = %v, want ErrUnsupportedVersion", err)
	}
}
