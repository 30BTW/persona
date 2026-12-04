package svc

// kbStamp is the zone and the first note, cut short: the rest of the package reads it.
func (s *Service) kbStamp() string { return clip(s.zoneName()+" "+s.kbSummary(), 12) }
