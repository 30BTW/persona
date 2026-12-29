package briefs

// ColdPromotion is one archived to-do's decoded brief and its link, ready to promote into the hot book.
type ColdPromotion struct {
	todoID string
	entry  *Entry
	link   TaskBriefLink
}

// NewColdPromotion builds one archived promotion row.
func NewColdPromotion(todoID string, entry *Entry, link TaskBriefLink) ColdPromotion {
	return ColdPromotion{todoID: todoID, entry: entry, link: link}
}

// TryPromoteCold installs the cold entries and links while holding the state lock, acquired non-blockingly in the same
// position as before (after the caller's reports lock). It returns false without running beside when the lock is busy.
//
// beside runs once per promoted row while the lock is held. It must do only the caller's own book work and MUST NOT
// call any method of this Book: the lock is not reentrant.
func (b *Book) TryPromoteCold(rows []ColdPromotion, beside func(todoID string)) bool {
	if !b.mu.TryLock() {
		return false
	}
	defer b.mu.Unlock()
	b.init()
	for _, row := range rows {
		if row.entry != nil {
			if b.briefs[row.link.Brief] == nil {
				b.briefs[row.link.Brief] = row.entry
			}
			b.links[row.todoID] = row.link
		}
		beside(row.todoID)
	}
	return true
}

// SweepSection is the combined transition + state lock a todo-history sweep holds for one batch. It is a named section,
// not two lock handles: TryLock takes writeMu then mu in that order, and Unlock releases both. It satisfies the
// records.TryAll try-locker shape structurally. Only the to-do sweep opens one.
type SweepSection struct {
	b    *Book
	held bool
}

// SweepSection returns a fresh sweep section for b. The caller passes it to the todo window's Sweep lock list in the
// position where the two book locks used to be.
func (b *Book) SweepSection() *SweepSection { return &SweepSection{b: b} }

// TryLock acquires writeMu then mu non-blockingly. On failure it releases any lock it took and leaves held false.
func (s *SweepSection) TryLock() bool {
	if !s.b.writeMu.TryLock() {
		return false
	}
	if !s.b.mu.TryLock() {
		s.b.writeMu.Unlock()
		return false
	}
	s.held = true
	return true
}

// Unlock releases both locks.
func (s *SweepSection) Unlock() {
	if !s.held {
		return
	}
	s.held = false
	s.b.mu.Unlock()
	s.b.writeMu.Unlock()
}

// Forget removes a to-do's link and, when the brief has no link left, the brief itself. It runs inside the sweep
// section while Sweep holds it; it is not a standalone lock entry point.
func (s *SweepSection) Forget(id string) {
	if !s.held {
		// Defensive: the sweep window only calls this from its drop callback under the acquired section.
		panic("briefs.SweepSection.Forget called without the sweep lock")
	}
	s.b.forgetLocked(id)
}

func (b *Book) forgetLocked(id string) {
	brief := b.links[id].Brief
	delete(b.links, id)
	if brief == "" {
		return
	}
	for _, l := range b.links {
		if l.Brief == brief {
			return
		}
	}
	delete(b.briefs, brief)
}
