package ownerwords

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwords/utterance/utteranceadapt"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// port serves the queue to built-in modules (modapi.OwnerUtterancePort).
type port struct{ w Words }

var _ modapi.OwnerUtterancePort = port{}

// errNoStore: this manager has no database, so no queue.
var errNoStore = errors.New("no database on this hub")

// Port is the queue as the module contract hands it to built-in modules; never to an extension.
func (w Words) Port() modapi.OwnerUtterancePort { return port{w: w} }

// OwnerUtterances reads one page, asking for one line more to tell whether another page follows.
func (p port) OwnerUtterances(ctx context.Context, q modapi.OwnerUtteranceQuery) (modapi.OwnerUtterancePage, error) {
	st := p.w.store()
	if st == nil {
		return modapi.OwnerUtterancePage{}, errNoStore
	}
	q, err := utteranceadapt.Query(q)
	if err != nil {
		return modapi.OwnerUtterancePage{}, err
	}
	read := db.OwnerUtteranceQuery{Since: q.Since, Until: q.Until, Limit: q.Limit + 1}
	for _, x := range q.Sources {
		read.Sources = append(read.Sources, string(x))
	}
	for _, x := range q.States {
		read.States = append(read.States, string(x))
	}
	if q.After != "" {
		at, id, ok := parseCursor(q.After)
		if !ok {
			return modapi.OwnerUtterancePage{}, errors.Join(modapi.ErrOwnerUtteranceInvalid, errors.New("not a cursor"))
		}
		read.AfterAt, read.AfterID = at, id
	}
	rows, err := st.OwnerUtterances(ctx, read)
	if err != nil {
		return modapi.OwnerUtterancePage{}, err
	}
	page := modapi.OwnerUtterancePage{Utterances: make([]modapi.OwnerUtterance, 0, min(len(rows), q.Limit))}
	for i, r := range rows {
		if i == q.Limit {
			last := rows[i-1]
			page.Next = cursor(last.At, last.ID)
			break
		}
		page.Utterances = append(page.Utterances, utteranceadapt.Utterance(record(r)))
	}
	return page, nil
}

// SortOwnerUtterance records a triage's result, at the manager's time.
func (p port) SortOwnerUtterance(ctx context.Context, sort modapi.OwnerUtteranceSort) error {
	st := p.w.store()
	if st == nil {
		return errNoStore
	}
	r, err := utteranceadapt.Triage(sort)
	if err != nil {
		return err
	}
	err = st.SortOwnerUtterance(ctx, db.OwnerUtteranceTriage{ID: r.ID, State: r.State, Triage: r.Triage, Reason: r.Reason,
		Model: r.Model, PromptVersion: r.PromptVersion, At: time.Now().UTC()})
	switch {
	case errors.Is(err, db.ErrUtteranceMissing):
		return modapi.ErrOwnerUtteranceMissing
	case errors.Is(err, db.ErrUtteranceCorrected):
		return modapi.ErrOwnerUtteranceCorrected
	}
	return err
}

// cursor names the line (at, id) a page ended on: "<unix nanoseconds>.<id>"; parseCursor reads it.
func cursor(at time.Time, id int64) modapi.OwnerUtteranceCursor {
	return modapi.OwnerUtteranceCursor(strconv.FormatInt(at.UnixNano(), 10) + "." + strconv.FormatInt(id, 10))
}

func parseCursor(c modapi.OwnerUtteranceCursor) (time.Time, int64, bool) {
	at, id, found := strings.Cut(string(c), ".")
	ns, err := strconv.ParseInt(at, 10, 64)
	n, err2 := strconv.ParseInt(id, 10, 64)
	if !found || err != nil || err2 != nil || n <= 0 {
		return time.Time{}, 0, false
	}
	return time.Unix(0, ns).UTC(), n, true
}
