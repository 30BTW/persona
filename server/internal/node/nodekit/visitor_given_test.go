package nodekit

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestOwnerSendOnly(t *testing.T) {
	guests, rooms := errors.New("guests"), errors.New("rooms")
	for _, c := range []struct {
		params                      string
		visitorSession, guest, room bool
		want                        error
	}{
		{params: `{}`},
		{params: `{"visitor":true}`, want: ErrVisitorMismatch},
		{params: `{"visitor":true}`, visitorSession: true},
		{params: `{}`, guest: true, want: guests},
		{params: `{}`, guest: true, room: true, want: rooms},
		{params: `{"visitor":true}`, visitorSession: true, room: true, want: rooms},
	} {
		if err := OwnerSendOnly(json.RawMessage(c.params), c.visitorSession, c.guest, c.room, guests, rooms); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if err := OwnerSendOnly(json.RawMessage(`{"visitor":"yes"}`), false, false, false, guests, rooms); err == nil {
		t.Error("a message whose sender cannot be read must not go in")
	}
}
