package mail

import (
	"bytes"
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

func newTestObserverConn(obs *searchResponseObserver) *searchObserverConn {
	c := &searchObserverConn{obs: obs}
	c.client = clientFrameParser{obs: obs}
	c.server = serverFrameParser{obs: obs}
	return c
}

func observerResult(t *testing.T, obs *searchResponseObserver, before uint64) (searchCommandResult, bool) {
	t.Helper()
	return obs.resultAfter(before)
}

func TestSearchResponseObserverAssociatesResponsesByCommandTag(t *testing.T) {
	obs := &searchResponseObserver{}
	conn := newTestObserverConn(obs)

	// Wrong ESEARCH tag must not be attributed to the active command.
	conn.observeClient([]byte("T1 UID SEARCH UID 1\r\n"))
	before := obs.completedSnapshot()
	conn.observeServer([]byte("* ESEARCH (TAG \"T2\") UID ALL 1:2\r\nT1 OK done\r\n"))
	if res, ok := observerResult(t, obs, before); !ok || res.hasSearchData {
		t.Fatalf("wrong-tag ESEARCH result = %+v, %v; want completed without search data", res, ok)
	}

	// Standard empty SEARCH before tagged OK is valid search data.
	conn.observeClient([]byte("T2 UID SEARCH UID 1\r\n"))
	before = obs.completedSnapshot()
	conn.observeServer([]byte("* SEARCH\r\nT2 OK done\r\n"))
	if res, ok := observerResult(t, obs, before); !ok || !res.hasSearchData {
		t.Fatalf("empty SEARCH result = %+v, %v; want completed with search data", res, ok)
	}

	// A pre-read SEARCH line after the tagged OK belongs to no active command.
	conn.observeClient([]byte("T3 UID SEARCH UID 1\r\n"))
	before = obs.completedSnapshot()
	conn.observeServer([]byte("T3 OK done\r\n* SEARCH 1 2\r\n"))
	if res, ok := observerResult(t, obs, before); !ok || res.hasSearchData {
		t.Fatalf("pre-read SEARCH result = %+v, %v; want completed without search data", res, ok)
	}

	// Matching ESEARCH correlator and untagged ESEARCH without correlator both count.
	conn.observeClient([]byte("T4 UID SEARCH UID 1\r\n"))
	before = obs.completedSnapshot()
	conn.observeServer([]byte("* ESEARCH (TAG \"T4\") UID ALL 1\r\nT4 OK done\r\n"))
	if res, ok := observerResult(t, obs, before); !ok || !res.hasSearchData {
		t.Fatalf("matching ESEARCH result = %+v, %v; want completed with search data", res, ok)
	}
	conn.observeClient([]byte("T5 UID SEARCH UID 1\r\n"))
	before = obs.completedSnapshot()
	conn.observeServer([]byte("* ESEARCH UID ALL 1\r\nT5 OK done\r\n"))
	if res, ok := observerResult(t, obs, before); !ok || !res.hasSearchData {
		t.Fatalf("uncorrelated ESEARCH result = %+v, %v; want completed with search data", res, ok)
	}
}

func TestSearchResponseObserverLiteralFraming(t *testing.T) {
	tests := []struct {
		name   string
		server string
		want   bool
	}{
		{"status text ending braces is not a literal", "* OK done {5}\r\n* SEARCH\r\nT1 OK done\r\n", true},
		{"tagged text ending braces is not a literal", "T1 OK done {5}\r\n", false},
		{"literal containing search text is skipped", "* 1 FETCH (UID 1 BODY[] {14}\r\n* SEARCH 1 2\r\n)\r\nT1 OK done\r\n", false},
		{"multiple literals then real search", "* 1 FETCH (UID 1 BODY[] {2}\r\nhi BODY[TEXT] {2}\r\nhi)\r\n* SEARCH 1\r\nT1 OK done\r\n", true},
		{"literal marker split across chunks", "* 1 FETCH (UID 1 BODY[] {2}\r\nhi)\r\n* SEARCH\r\nT1 OK done\r\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			obs := &searchResponseObserver{}
			conn := newTestObserverConn(obs)
			conn.observeClient([]byte("T1 UID SEARCH UID 1\r\n"))
			before := obs.completedSnapshot()
			chunks := []string{tc.server}
			if tc.name == "literal marker split across chunks" {
				chunks = []string{"* 1 FETCH (UID 1 BODY[] {2}\r", "\nhi)\r\n* SEAR", "CH\r\nT1 OK", " done\r\n"}
			}
			for _, chunk := range chunks {
				conn.observeServer([]byte(chunk))
			}
			res, ok := observerResult(t, obs, before)
			if !ok || res.hasSearchData != tc.want {
				t.Fatalf("result = %+v, %v; want completed with hasSearchData=%v", res, ok, tc.want)
			}
		})
	}
}

func TestSearchResponseObserverRapidModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		obs := &searchResponseObserver{}
		conn := newTestObserverConn(obs)
		conn.observeClient([]byte("T1 UID SEARCH UID 1\r\n"))
		before := obs.completedSnapshot()
		var stream bytes.Buffer
		expectSearch := rapid.Bool().Draw(rt, "expect_search")
		n := rapid.IntRange(0, 5).Draw(rt, "n")
		for i := range n {
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("kind_%d", i)) {
			case 0:
				stream.WriteString("* OK done {5}\r\n")
			case 1:
				lit := "* SEARCH 1\r\n"
				fmt.Fprintf(&stream, "* 1 FETCH (UID 1 BODY[] {%d}\r\n%s)\r\n", len(lit), lit)
			case 2:
				stream.WriteString("* 1 FETCH (UID 1 BODY[] {2}\r\nhi BODY[TEXT] {2}\r\nhi)\r\n")
			default:
				stream.WriteString("* SEARCHX\r\n")
			}
		}
		if expectSearch {
			if rapid.Bool().Draw(rt, "esearch") {
				stream.WriteString("* ESEARCH (TAG \"T1\") UID ALL 1\r\n")
			} else {
				stream.WriteString("* SEARCH 1\r\n")
			}
		}
		stream.WriteString("T1 OK done\r\n")
		data := stream.Bytes()
		for len(data) > 0 {
			take := rapid.IntRange(1, min(len(data), 13)).Draw(rt, fmt.Sprintf("chunk_%d", len(data)))
			conn.observeServer(data[:take])
			data = data[take:]
		}
		res, ok := observerResult(t, obs, before)
		if !ok || res.hasSearchData != expectSearch {
			rt.Fatalf("result = %+v, %v; want hasSearchData=%v (stream %q)", res, ok, expectSearch, stream.String())
		}
	})
}
