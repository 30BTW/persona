package main

// Only anonymous source states cross the process boundary. The answer indexes
// this round's approved list. It cannot name a connector, chat, path or cursor.
type sourceState struct {
	State       string `json:"state"`
	Requeue     bool   `json:"requeue,omitempty"`
	ModeChanged bool   `json:"mode_changed,omitempty"`
}

func (s sourceState) due() bool {
	return s.State == "" || s.State == "deferred" && (s.Requeue || s.ModeChanged)
}

func prepare(states []sourceState) []int {
	order := []int{}
	for i, s := range states {
		if s.due() {
			order = append(order, i)
		}
	}
	return order
}
