package httpauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestForwardedHTTPSUsesRightmostProxyEntry(t *testing.T) {
	cases := []struct {
		name      string
		xfp       []string
		forwarded []string
		want      bool
	}{
		{
			name: "spoofed leftmost X-Forwarded-Proto rejected",
			xfp:  []string{"https, http"},
			want: false,
		},
		{
			name: "spoofed earlier X-Forwarded-Proto header rejected",
			xfp:  []string{"https", "http"},
			want: false,
		},
		{
			name: "rightmost comma X-Forwarded-Proto https accepted",
			xfp:  []string{"http, https"},
			want: true,
		},
		{
			name: "rightmost X-Forwarded-Proto header https accepted",
			xfp:  []string{"http", "https"},
			want: true,
		},
		{
			name: "trailing empty X-Forwarded-Proto entry rejected",
			xfp:  []string{"https, "},
			want: false,
		},
		{
			name:      "empty X-Forwarded-Proto falls back to Forwarded",
			xfp:       []string{""},
			forwarded: []string{"proto=https"},
			want:      true,
		},
		{
			name:      "spoofed leftmost Forwarded element rejected",
			forwarded: []string{"proto=https, proto=http"},
			want:      false,
		},
		{
			name:      "spoofed earlier Forwarded header rejected",
			forwarded: []string{"proto=https", "proto=http"},
			want:      false,
		},
		{
			name:      "rightmost Forwarded element without proto does not fall back",
			forwarded: []string{"proto=https", "for=192.0.2.1"},
			want:      false,
		},
		{
			name:      "rightmost Forwarded element with quoted https accepted",
			forwarded: []string{"proto=http", `for=192.0.2.1;proto="https"`},
			want:      true,
		},
		{
			name:      "quoted comma inside Forwarded parameter ignored when splitting hops",
			forwarded: []string{`proto=http, by="edge,1";proto=https`},
			want:      true,
		},
		{
			name:      "rightmost X-Forwarded-Proto http overrides Forwarded https",
			xfp:       []string{"https, http"},
			forwarded: []string{"proto=https"},
			want:      false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://hub.example/api/v1/auth/password/state", nil)
			if tc.xfp != nil {
				req.Header["X-Forwarded-Proto"] = append([]string(nil), tc.xfp...)
			}
			if tc.forwarded != nil {
				req.Header["Forwarded"] = append([]string(nil), tc.forwarded...)
			}
			if got := ForwardedHTTPS(req); got != tc.want {
				t.Fatalf("ForwardedHTTPS() = %v, want %v (X-Forwarded-Proto=%q Forwarded=%q)", got, tc.want, tc.xfp, tc.forwarded)
			}
		})
	}
}
