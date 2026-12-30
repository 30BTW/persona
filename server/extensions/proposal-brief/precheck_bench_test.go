package proposalbrief

import (
	"strings"
	"testing"
)

var benchSinkBool bool

func BenchmarkHasInventedURLUnclosedLinksPathological(b *testing.B) {
	input := strings.Repeat("[a](", 24000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSinkBool = hasInventedURL(input, "")
	}
}

func BenchmarkHasInventedURLUnclosedAngleLinksPathological(b *testing.B) {
	cases := []struct {
		name  string
		input string
	}{
		{"repeated_angle_open", strings.Repeat("[a](<", 24000)},
		{"repeated_angle_space", strings.Repeat("[a](<x ", 24000)},
		{"repeated_angle_nested_scheme", strings.Repeat("[a](<//x<", 24000)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchSinkBool = hasInventedURL(tc.input, "")
			}
		})
	}
}
