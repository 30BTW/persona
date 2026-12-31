package assistantwire

import "encoding/json"

// OptionalDepth preserves an omitted edit, a JSON null and an explicit string.
type OptionalDepth struct {
	present bool
	value   *string
}

func (d *OptionalDepth) UnmarshalJSON(raw []byte) error {
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if value != nil {
		if err := ValidateDepth(*value); err != nil {
			return err
		}
	}
	*d = OptionalDepth{present: true, value: value}
	return nil
}

func (d OptionalDepth) MarshalJSON() ([]byte, error) { return json.Marshal(d.value) }

// Edit maps explicit null to a clear and leaves omitted fields untouched.
func (d OptionalDepth) Edit() *string {
	if !d.present {
		return nil
	}
	var depth string
	if d.value != nil {
		depth = *d.value
	}
	return &depth
}

// TodoUpdateFields preserves presence, including explicit nulls, for todo_update.
// The manager adds the separate outward reply receipt to these fields.
type TodoUpdateFields struct {
	ID                  TaskID          `json:"id"`
	AskValid            json.RawMessage `json:"ask_valid"`
	AskSuperseded       json.RawMessage `json:"ask_superseded"`
	AskUnknown          json.RawMessage `json:"ask_unknown"`
	Title               json.RawMessage `json:"title"`
	Notes               json.RawMessage `json:"notes"`
	Due                 json.RawMessage `json:"due"`
	Remind              json.RawMessage `json:"remind"`
	Depth               OptionalDepth   `json:"depth,omitzero"`
	Priority            json.RawMessage `json:"priority"`
	Project             json.RawMessage `json:"project"`
	Audience            json.RawMessage `json:"audience"`
	DirectionID         json.RawMessage `json:"direction_id"`
	ConversationID      json.RawMessage `json:"conversation_id"`
	WaitingKind         json.RawMessage `json:"waiting_kind"`
	WaitingOn           json.RawMessage `json:"waiting_on"`
	ItemType            json.RawMessage `json:"item_type"`
	PartOf              json.RawMessage `json:"part_of"`
	After               json.RawMessage `json:"after"`
	TransferSupervision bool            `json:"transfer_supervision"`
}

// SourceCheck reports whether the invocation must use the isolated review path.
func (a *TodoUpdateFields) SourceCheck() bool {
	return a.AskValid != nil || a.AskUnknown != nil || a.AskSuperseded != nil
}
