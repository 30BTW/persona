package capturelive

// feedSpeech is what a meeting bot says of speaking in the meeting over its feed.
type feedSpeech struct {
	said bool // anything yet: a bot that just came back has not
	can  bool
	why  string // why it cannot, "" when it gives no reason
}

// saySpeech keeps what f's bot says now, and tells the listener when that is news.
func (f *feedConn) saySpeech(change func(*feedSpeech)) {
	f.mu.Lock()
	was := f.speech
	f.speech.said = true
	change(&f.speech)
	news := f.speech != was
	f.mu.Unlock()
	if news && f.s.speechChanged != nil {
		f.s.speechChanged(f.id)
	}
}

// Speech is whether recording id's meeting bot can speak in it now and, when it cannot, why ("" when it gives no
// reason). said: a bot is there and said so; while none is, or one is just back, what was known before stands.
func (s *Service) Speech(id string) (can bool, why string, said bool) {
	s.feedMu.Lock()
	defer s.feedMu.Unlock()
	for f := range s.feeds {
		if f.id != id {
			continue
		}
		f.mu.Lock()
		speech := f.speech
		if !f.started || f.ended {
			speech = feedSpeech{}
		}
		f.mu.Unlock()
		if speech.can {
			return true, "", true
		}
		if speech.said {
			why, said = speech.why, true
		}
	}
	return false, why, said
}
