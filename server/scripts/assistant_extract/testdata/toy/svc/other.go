package svc

import "strconv"

// Remember keeps a note.
func (s *Service) Remember(note string) { s.kbAdd(note) }

func (s *Service) recordingDays(n int) []string {
	var out []string
	for i := range n {
		out = append(out, "day"+strconv.Itoa(i))
	}
	return out
}

func days() string { return kbDays([]string{oneLine("a\nb")}) }

// harness embeds the Service, as the root's test harnesses do: what it reaches through it is rewritten too.
type harness struct{ *Service }

func (h harness) add() { h.kbAdd("from the harness") }

// Stamp is what the rest of the package reads of the set (export kbStamp Stamp).
func (s *Service) Stamp() string { return s.kbStamp() }
