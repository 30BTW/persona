package approval

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// maxExecutionNumberExponent bounds plain-decimal expansion. A canonical number
// such as 1e1000000 stays scientific instead of allocating a huge decimal string.
const maxExecutionNumberExponent = 100

// ExecutionJSON returns an arbitrary JSON value in the form an executor sees
// after a restart: canonicalized keys and numbers, with finite decimals written
// as ordinary decimal notation (0.5 rather than 5e-1). The persistent canonical form
// is unchanged; callers that persist identity still use proto.CanonicalJSON.
func ExecutionJSON(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	canonical, err := proto.CanonicalJSON(raw)
	if err != nil {
		return bytes.Clone(raw)
	}
	return executionJSON(canonical)
}

// executionJSON converts canonical numbers into plain decimal notation for the
// operation that will run. Other values keep their exact number. The descriptor's
// stored, canonical form is not changed.
func executionJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return bytes.Clone(raw)
	}
	value = executionValue(value)
	out, err := json.Marshal(value)
	if err != nil {
		return bytes.Clone(raw)
	}
	return out
}

func executionValue(value any) any {
	switch v := value.(type) {
	case json.Number:
		return executionNumber(v)
	case []any:
		for i, item := range v {
			v[i] = executionValue(item)
		}
	case map[string]any:
		for key, item := range v {
			v[key] = executionValue(item)
		}
	}
	return value
}

// executionNumber spells a finite canonical number as plain decimal notation.
// scale is the power of ten after the significant digits: the value is
// digits * 10^scale. Canonical form has already removed trailing zeroes.
func executionNumber(number json.Number) json.Number {
	raw := number.String()
	mantissa := raw
	exponent := 0
	if at := strings.IndexAny(raw, "eE"); at >= 0 {
		mantissa = raw[:at]
		parsed, err := strconv.Atoi(raw[at+1:])
		if err != nil || parsed < -maxExecutionNumberExponent || parsed > maxExecutionNumberExponent {
			return number
		}
		exponent = parsed
	}
	sign := ""
	if strings.HasPrefix(mantissa, "-") {
		sign, mantissa = "-", mantissa[1:]
	}
	fractionDigits := 0
	if dot := strings.IndexByte(mantissa, '.'); dot >= 0 {
		fractionDigits = len(mantissa) - dot - 1
		mantissa = mantissa[:dot] + mantissa[dot+1:]
	}
	digits := strings.TrimLeft(mantissa, "0")
	if digits == "" {
		return json.Number("0")
	}
	scale := exponent - fractionDigits
	if scale >= 0 {
		return json.Number(sign + digits + strings.Repeat("0", scale))
	}
	shift := -scale
	if shift >= len(digits) {
		return json.Number(sign + "0." + strings.Repeat("0", shift-len(digits)) + digits)
	}
	cut := len(digits) - shift
	return json.Number(sign + digits[:cut] + "." + digits[cut:])
}
