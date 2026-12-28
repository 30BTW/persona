package wire

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ErrMessageTooLarge reports a message rejected for exceeding the size cap.
var ErrMessageTooLarge = errors.New("message too large")

// MessageTooLargeError describes a message rejected for exceeding a byte limit.
type MessageTooLargeError struct {
	Size  int64 // reported or observed byte size; 0 when unknown
	Limit int64
}

func (e *MessageTooLargeError) Error() string {
	if e.Size > 0 {
		return fmt.Sprintf("%s: %d bytes, the limit is %d", ErrMessageTooLarge, e.Size, e.Limit)
	}
	return fmt.Sprintf("%s: exceeds limit of %d bytes", ErrMessageTooLarge, e.Limit)
}

func (e *MessageTooLargeError) Unwrap() error { return ErrMessageTooLarge }

func (*MessageTooLargeError) Code() string { return "mail_message_too_large" }

func (*MessageTooLargeError) HTTPStatus() int { return http.StatusRequestEntityTooLarge }

// IMAPLimits combines session rotation, idle checks and paging budgets.
type IMAPLimits struct {
	MaxAge                   time.Duration
	IdleTimeout              time.Duration
	ProbeAfter               time.Duration
	ProbeWait                time.Duration
	Scan                     LocalScan
	Fetch                    PageFetch
	MaxMessageBytes          int64 // 0 uses default MaxMessageBytes
	MaxListHeaderBytes       int64 // 0 uses default list header cap
	MaxListSectionDrainBytes int64 // 0 uses default list section drain cap
}

// LocalScan bounds one page of a local header search.
type LocalScan struct {
	Batch  int // envelopes per FETCH: small, since one batch of old mail can take seconds (NetEase 163)
	Budget int // messages looked at per page
	// Time is how long a page may search, counted from the start of its IMAP work (SELECT and the server's own
	// search included), so the matches can still be fetched inside the operation timeout.
	Time time.Duration
}

// PageFetch bounds the summary fetch of one page.
type PageFetch struct {
	Batch   int           // summaries per FETCH
	Reserve time.Duration // no further batch once the operation has less than this left
}
