package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	fsrs "github.com/open-spaced-repetition/go-fsrs/v4"
)

var errExamAnswer = errors.New("ask for the practice question again before checking its answer")

type examQuestion struct {
	Card     string `json:"card"`
	Topic    string `json:"topic"`
	Prompt   string `json:"question"`
	Reason   string `json:"reason"`
	Revision string `json:"revision"`
}

// A separate answer read must refer to the same version of a question.
// Keep a process-local key so a revision cannot be used as an offline
// answer key. On restart the learner can simply request new questions.
var rehearsalKey = sync.OnceValue(func() [32]byte {
	var key [32]byte
	rand.Read(key[:])
	return key
})

type rehearsalText struct{ ID, Topic, Prompt, Answer string }

func textOf(c *Card) rehearsalText {
	return rehearsalText{c.ID, topicOf(c), c.Front, c.Back}
}

func (v rehearsalText) revision() string {
	key := rehearsalKey()
	mac := hmac.New(sha256.New, key[:])
	// All fields are plain strings. JSON framing distinguishes boundaries
	// even when a card includes arbitrary punctuation and line breaks.
	encoded, _ := json.Marshal(v)
	mac.Write(encoded)
	return hex.EncodeToString(mac.Sum(nil))
}

type rehearsalCandidate struct {
	id       string
	priority int
	at       time.Time
	reason   string
}

func rankExamCard(card forecastCard, seen bool, deadline time.Time) rehearsalCandidate {
	if seen {
		return rehearsalCandidate{card.id, 3, card.schedule.Due, "scheduled_practice"}
	}
	if card.schedule.State == fsrs.New {
		return rehearsalCandidate{card.id, 1, card.created, "new"}
	}
	if card.schedule.Due.Before(deadline) {
		return rehearsalCandidate{card.id, 0, card.schedule.Due, "missed_review"}
	}
	return rehearsalCandidate{card.id, 2, card.schedule.Due, "due_later"}
}

// Prefer gaps in the whole-deck schedule. Rotate between topics within
// each group so that a large deck cannot crowd out a smaller one.
func (d examDeck) rehearse(ctx context.Context, seen map[string]bool, n int) ([]examQuestion, error) {
	var groups [4][][]rehearsalCandidate
	for i := range groups {
		groups[i] = make([][]rehearsalCandidate, len(d.topics))
	}
	for _, c := range d.cards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		topic, ok := d.byCard[c.id]
		if !ok {
			continue
		}
		row := rankExamCard(c, seen[c.id], d.deadline)
		group := groups[row.priority]
		group[topic] = append(group[topic], row)
	}
	questions := make([]examQuestion, 0, n)
	for _, group := range groups {
		for _, topic := range group {
			slices.SortFunc(topic, func(a, b rehearsalCandidate) int {
				return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.id, b.id))
			})
		}
		for i := 0; ; i++ {
			more := false
			for _, topic := range group {
				if i >= len(topic) {
					continue
				}
				more = true
				row := topic[i]
				v := d.text[row.id]
				questions = append(questions, examQuestion{Card: v.ID, Topic: v.Topic, Prompt: v.Prompt, Reason: row.reason, Revision: v.revision()})
				if len(questions) == n {
					return questions, ctx.Err()
				}
			}
			if !more {
				break
			}
		}
	}
	return questions, ctx.Err()
}

func (a *app) examAnswer(ctx context.Context, raw json.RawMessage) (string, error) {
	fields, err := examFields(raw)
	var id, revision string
	if err != nil || len(fields) != 2 || json.Unmarshal(fields["card"], &id) != nil || json.Unmarshal(fields["revision"], &revision) != nil ||
		id == "" || len(id) > 64 || len(revision) != 64 {
		return "", errExamAnswer
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	card := a.st.Cards[id]
	if card == nil || card.ID != id || card.Suspended {
		return "", errExamAnswer
	}
	v := textOf(card)
	if !hmac.Equal([]byte(revision), []byte(v.revision())) {
		return "", errExamAnswer
	}
	data, err := json.Marshal(struct {
		Card   string `json:"card"`
		Answer string `json:"answer"`
		Graded bool   `json:"graded"`
	}{id, v.Answer, false})
	return string(data), err
}
