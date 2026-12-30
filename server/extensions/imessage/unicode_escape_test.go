package imessage

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateObjectRejectsUnpairedUTF16SurrogateEscapes(t *testing.T) {
	opts := strictOptions{AllowUnknown: true, AllowedTopLevel: []string{"chat", "query"}}
	backslash := string(rune(0x5C))
	// "esc" turns the $ placeholder into a JSON backslash so the test source stays plain ASCII.
	esc := func(s string) string { return strings.ReplaceAll(s, "$", backslash) }

	bad := []struct {
		name string
		raw  string
	}{
		{"lone high in value", esc(`{"chat":"a$ud800b"}`)},
		{"lone low in value", esc(`{"chat":"a$udc00b"}`)},
		{"lone high in key", esc(`{"$ud800":1}`)},
		{"lone high in nested array", esc(`{"chat":["$ud800"]}`)},
		{"high followed by high", esc(`{"chat":"$ud83d$ud83d"}`)},
		{"low followed by high", esc(`{"chat":"$ude00$ud83d"}`)},
		{"high followed by non-surrogate", esc(`{"chat":"$ud83d$u0041"}`)},
		{"high followed by escaped backslash", esc(`{"chat":"$ud83d$$udc00"}`)},
		{"high at end of string", esc(`{"chat":"$ud83d"}`)},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if err := strictValidateObject([]byte(tc.raw), opts); !errors.Is(err, strictErrInvalidJSON) {
				t.Fatalf("strictValidateObject(%s) = %v, want strictErrInvalidJSON", tc.raw, err)
			}
			var dst struct {
				Chat string `json:"chat"`
			}
			if err := strictDecodeObject([]byte(tc.raw), &dst, opts); !errors.Is(err, strictErrInvalidJSON) {
				t.Fatalf("strictDecodeObject(%s) = %v, want strictErrInvalidJSON", tc.raw, err)
			}
		})
	}

	valid := []struct {
		name string
		raw  string
		want string
	}{
		{"valid surrogate pair", esc(`{"chat":"$ud83d$ude00"}`), string(rune(0x1F600))},
		{"valid pair uppercase hex", esc(`{"chat":"$uD83D$uDE00"}`), string(rune(0x1F600))},
		{"escaped backslash before u text", esc(`{"chat":"$$ud800"}`), backslash + "ud800"},
		{"literal non-surrogate escapes", esc(`{"chat":"$u4e2d$u2028"}`), string(rune(0x4E2D)) + string(rune(0x2028))},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			var dst struct {
				Chat string `json:"chat"`
			}
			if err := strictDecodeObject([]byte(tc.raw), &dst, opts); err != nil {
				t.Fatalf("strictDecodeObject(%s) = %v, want nil", tc.raw, err)
			}
			if dst.Chat != tc.want {
				t.Fatalf("decoded chat = %q, want %q", dst.Chat, tc.want)
			}
		})
	}
}
