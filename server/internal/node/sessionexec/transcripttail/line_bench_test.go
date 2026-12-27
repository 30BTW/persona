package transcripttail

import (
	"strings"
	"testing"
)

func BenchmarkLineTime(b *testing.B) {
	pad := strings.Repeat("a", 4096)
	cases := []struct {
		name string
		line []byte
	}{
		{
			name: "compact",
			line: []byte(`{"type":"user","message":{"content":"` + pad + `"},"timestamp":"2026-05-01T12:34:56.789Z"}`),
		},
		{
			name: "spaced",
			line: []byte(`{"type": "user", "message": {"content": "` + pad + `"}, "timestamp": "2026-05-01T12:34:56.789Z"}`),
		},
		{
			name: "escaped_in_body",
			line: []byte(`{"timestamp":"2026-05-01T12:34:56.789Z","message":{"content":"` + pad + ` \"timestamp\":\"2020-01-01T00:00:00Z\""}}`),
		},
		{
			name: "no_timestamp",
			line: []byte(`{"type":"progress","message":{"content":"` + pad + `"}}`),
		},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.line)))
			b.ReportAllocs()
			for b.Loop() {
				_ = LineTime(tc.line)
			}
		})
	}
}
