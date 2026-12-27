package office

import (
	"strconv"
	"strings"
)

// Normalize the decimal spelling without converting identifiers such as
// 9007199254740993 to a binary float. Retain the original text for previews.
// The exponent stays a small integer and never determines an allocation.
func decimalKey(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 1024 {
		return "", errCompare
	}
	sign := ""
	if s[0] == '-' || s[0] == '+' {
		if s[0] == '-' {
			sign = "-"
		}
		s = s[1:]
	}
	exp := 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.ParseInt(s[i+1:], 10, 32)
		if err != nil || e < -10000 || e > 10000 {
			return "", errCompare
		}
		exp = int(e)
		s = s[:i]
	}
	whole, part, _ := strings.Cut(s, ".")
	digits := whole + part
	if digits == "" {
		return "", errCompare
	}
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return "", errCompare
		}
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return "0", nil
	}
	significant := strings.TrimRight(digits, "0")
	exp += len(digits) - len(significant) - len(part)
	return sign + significant + "e" + strconv.Itoa(exp), nil
}

func (c *savedCell) normalize() error {
	if !c.hasValue || c.value == "" && c.formula != "" && c.kind != "text" {
		c.hasValue = false
		return nil
	}
	c.key = c.value
	switch c.kind {
	case "number":
		key, err := decimalKey(c.value)
		if err != nil {
			return err
		}
		c.key = key
	case "boolean":
		switch strings.TrimSpace(c.value) {
		case "1", "true":
			c.key = "1"
		case "0", "false":
			c.key = "0"
		default:
			return errCompare
		}
	}
	return nil
}
