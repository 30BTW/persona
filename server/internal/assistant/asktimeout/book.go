// Package asktimeout keeps the due Agent questions the question timeout leaves waiting (assistant/ask_timeout.go): the
// owner's, for good, and those whose turn could not be read, until a recheck. By card id and the time the card was
// asked, so the check does not read every one of them again each time; an entry goes with its card.
//
//persona:layer library
package asktimeout

import (
	"sync"
	"time"
)

// Book is the questions left waiting. The zero Book is empty and ready to use. Its lock is a leaf: no method calls out
// while holding it.
type Book struct {
	mu   sync.Mutex
	left map[string]left
}

type left struct {
	asked time.Time
	owner bool      // the owner's: never answered by the timeout
	until time.Time // not the owner's as far as known: looked at again from then
}

// Keep drops every entry whose card live does not name: its card ended.
func (b *Book) Keep(live func(card string) bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.left {
		if !live(id) {
			delete(b.left, id)
		}
	}
}

// Waits says whether the card asked at asked is still left waiting at now: the owner's, or not yet due a recheck. A
// card asked again (another asked time) is not.
func (b *Book) Waits(card string, asked, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, seen := b.left[card]
	return seen && l.asked.Equal(asked) && (l.owner || now.Before(l.until))
}

// Leave records the card asked at asked as left waiting: for good when owner, else until until.
func (b *Book) Leave(card string, asked time.Time, owner bool, until time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.left == nil {
		b.left = map[string]left{}
	}
	b.left[card] = left{asked: asked, owner: owner, until: until}
}
