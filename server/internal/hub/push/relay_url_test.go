package push

import "testing"

func TestValidRelayURL(t *testing.T) {
	for url, want := range map[string]bool{
		"https://relay.example": true, "https://relay.example/v1": true, "http://localhost:8080": true, "http://127.0.0.1:1": true,
		"http://relay.example": false, "https://relay.example?x=1": false, "https://": false, "ftp://relay.example": false, "": false, "://": false,
	} {
		if got := ValidRelayURL(url); got != want {
			t.Errorf("%q: %v, want %v", url, got, want)
		}
	}
}
