package askround

import (
	"context"
	"errors"
	"time"
)

// AnswerSendWait bounds sending the owner's written answer, and what follows it, each: the send may wait on the node or
// on the store.
var AnswerSendWait = 90 * time.Second

// ErrNotSaved: the queue a message to the asking conversation has to wait in could not be saved, so it waits nowhere.
var ErrNotSaved = errors.New("the relay queue could not be saved")

// ReturnAnswer sends the owner's written answer to the asking conversation. It counts as given (finish) only once it
// went in or is saved in the queue: a send that ends in ErrNotSaved is tried again every gap, until the time is up or
// the manager ends. Otherwise the claim is given back, so that the question waits for the owner again.
func ReturnAnswer(ended <-chan struct{}, gap time.Duration, send, finish func(context.Context) error, giveBack func(context.Context, error)) {
	err := sendUntilSaved(ended, gap, send)
	// What follows has a time of its own: the send may have used up its own.
	ctx, cancel := context.WithTimeout(context.Background(), AnswerSendWait)
	defer cancel()
	if err == nil {
		err = finish(ctx)
	}
	if err != nil {
		giveBack(ctx, err)
	}
}

func sendUntilSaved(ended <-chan struct{}, gap time.Duration, send func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), AnswerSendWait)
	defer cancel()
	for {
		err := send(ctx)
		if !errors.Is(err, ErrNotSaved) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-ended:
			return err
		case <-time.After(gap):
		}
	}
}
