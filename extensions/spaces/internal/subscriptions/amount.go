package subscriptions

import (
	"strconv"
	"strings"
)

// Amounts are thousandths of the common space unit. At most 5,000
// subscriptions can renew once a month for 24 months. Even at the
// per-record limit the sum stays below 1.2e17 thousandths.
type amount int64

func parseAmount(value any) (amount, bool) {
	f, ok := value.(float64)
	if !ok || f <= -1e9 || f >= 1e9 {
		return 0, false
	}
	// Recover the shortest spelling that round-trips through the kernel.
	// Multiplying the binary float by 1000 would introduce rounding.
	whole, fraction, _ := strings.Cut(strconv.FormatFloat(f, 'f', -1, 64), ".")
	if len(fraction) > 3 {
		return 0, false
	}
	n, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 3-len(fraction)), 10, 64)
	return amount(n), err == nil
}

func (a amount) text() string {
	if a < 0 {
		return "-" + (-a).text()
	}
	// Prefix the remainder with a 1 to retain leading zeroes like .005.
	digits := strconv.FormatInt(1000+int64(a%1000), 10)
	fraction := strings.TrimRight(digits[1:], "0")
	s := strconv.FormatInt(int64(a/1000), 10)
	if fraction != "" {
		s += "." + fraction
	}
	return s
}
