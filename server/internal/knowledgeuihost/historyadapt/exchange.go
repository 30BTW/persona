package historyadapt

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	strict "encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

const bridgeVersion = 2
const frameLimit = 16 << 20

type engineRequest struct {
	V      int       `json:"v"`
	Round  string    `json:"round"`
	Seq    int       `json:"seq"`
	Kind   string    `json:"kind"`
	Now    time.Time `json:"now"`
	Result any       `json:"result,omitempty"`
}

type engineOp struct {
	V     int             `json:"v"`
	Round string          `json:"round"`
	Seq   int             `json:"seq"`
	Op    string          `json:"op"`
	Args  json.RawMessage `json:"args,omitempty"`
}

func unpack(data []byte, v any) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) || strict.Unmarshal(data, v, strict.RejectUnknownMembers(true), json.FormatDurationAsNano(true)) != nil {
		return errStep
	}
	return nil
}

func (req engineRequest) send(ctx context.Context, slot knowledgeuihost.Installation) (engineOp, error) {
	var op engineOp
	data, err := json.Marshal(req)
	if len(data) > frameLimit {
		return op, errFrame
	}
	if err != nil {
		return op, errStep
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var raw json.RawMessage
	_, err = slot.CallJSON(ctx, http.MethodPost, "/step", data, "", &raw)
	switch status, _ := extmgr.AnswerStatus(err); status {
	case http.StatusRequestEntityTooLarge:
		return op, errFrame
	case http.StatusBadRequest:
		if req.Kind == "probe" {
			return op, errVersion
		}
	case http.StatusUpgradeRequired, http.StatusNotFound, http.StatusMethodNotAllowed:
		return op, errVersion
	}
	if err != nil {
		return op, err
	}
	if len(raw) > frameLimit {
		return op, errFrame
	}
	if unpack(raw, &op) != nil {
		return op, errStep
	}
	if op.V != bridgeVersion {
		return op, errVersion
	}
	if op.Round != req.Round || op.Seq != req.Seq || op.Op == "" {
		return op, errStep
	}
	return op, nil
}

var errFrame = errors.New("history frame too large")
var errStep = errors.New("invalid history step")
var errVersion = errors.New("history step version mismatch")

// An empty round asks about compatibility before binding an account or
// disclosing any source facts. It cannot authorize a read.
func checkVersion(ctx context.Context, slot knowledgeuihost.Installation) error {
	if slot == nil {
		return errVersion
	}
	req := engineRequest{V: bridgeVersion, Round: rand.Text(), Kind: "probe", Now: time.Now().UTC()}
	op, err := req.send(ctx, slot)
	if err != nil {
		return err
	}
	if op.Op != "done" || len(op.Args) > 0 {
		return errStep
	}
	return nil
}

func historyZone(zone *time.Location) *time.Location {
	if zone == nil || zone.String() == "" || zone.String() == "Local" {
		return nil
	}
	loc, _ := time.LoadLocation(zone.String())
	return loc
}

func chatRefs(raw []string, refs map[string]string) []string {
	var out []string
	for _, name := range raw {
		name = strings.TrimSpace(name)
		for id, ref := range refs {
			prefix, tail, ok := strings.Cut(id, "-")
			if name != "" && (name == id || ok && prefix != "" && name == tail) && !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}
