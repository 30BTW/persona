package channelpace

import (
	"errors"
	"time"
)

// ErrStateUnread is returned when the channels state could not be loaded.
var ErrStateUnread = errors.New("the channels' state could not be read")

// ForgetTimeout bounds the durable state write an unbind performs.
const ForgetTimeout = 10 * time.Second
