package db

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// titlesKey is where a payload says whose the card's titles are (proto.Interaction.Titles), which its JSON form leaves out.
const titlesKey = "titles"

// interactionPayload is ix as the interactions table keeps it: its JSON form and whose its titles are.
func interactionPayload(ix proto.Interaction) ([]byte, error) {
	payload, err := json.Marshal(ix)
	if err != nil || ix.Titles == (proto.CardTitles{}) {
		return payload, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	if fields[titlesKey], err = json.Marshal(ix.Titles); err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}

// interactionOf is the card payload keeps. Whose its titles are is not known of one kept before that was.
func interactionOf(payload []byte) (ix proto.Interaction, err error) {
	if err := json.Unmarshal(payload, &ix); err != nil || !bytes.Contains(payload, []byte(`"`+titlesKey+`"`)) {
		return ix, err
	}
	var beside struct {
		Titles proto.CardTitles `json:"titles"`
	}
	err = json.Unmarshal(payload, &beside)
	ix.Titles = beside.Titles
	return ix, err
}
