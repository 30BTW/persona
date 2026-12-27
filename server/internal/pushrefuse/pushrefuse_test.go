package pushrefuse

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type coded string

func (c coded) Error() string     { return string(c) }
func (c coded) RelayCode() string { return string(c) }

// A hub that asks for another try has answered, but not refused.
func TestWhatIsARefusal(t *testing.T) {
	for code, want := range map[string]struct{ answered, refused bool }{
		"invalid_params":    {true, true},
		"store_unavailable": {true, false},
		"try_again":         {true, false},
	} {
		for _, err := range []error{&rpc.Error{Code: code}, coded(code), fmt.Errorf("notify: %w", &rpc.Error{Code: code})} {
			if Answered(err) != want.answered || Refused(err) != want.refused {
				t.Errorf("%T %s: answered %v, refused %v", err, code, Answered(err), Refused(err))
			}
		}
	}
	for _, err := range []error{nil, &rpc.Error{Code: "stale_connection"}, context.DeadlineExceeded, errors.New("connection reset")} {
		if Refused(err) {
			t.Errorf("%v is taken for a refusal", err)
		}
	}
}
