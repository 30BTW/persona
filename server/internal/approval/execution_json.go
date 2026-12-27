package approval

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// maxExecutionNumberExponent bounds plain-integer expansion. A canonical number
// such as 1e1000000 stays scientific instead of allocating a huge decimal string.
const maxExecutionNumberExponent = 100

// executionJSON converts canonical numbers that are integers into plain decimal
// integers for the operation that will run. Other values keep their exact number.
// The descriptor's stored, canonical form is not changed.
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
		return executionInteger(v)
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

// executionInteger spells an integer-valued canonical number without an exponent.
// scale is the number of decimal zeroes following digits: the value is
// digits * 10^scale. Canonical form has already removed trailing zeroes, so a
// negative scale means a non-integer value.
func executionInteger(number json.Number) json.Number {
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
	if scale < 0 {
		return number
	}
	return json.Number(sign + digits + strings.Repeat("0", scale))
}
