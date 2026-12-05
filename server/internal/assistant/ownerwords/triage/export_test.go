package triage

import "time"

// RenewEvery makes t renew its round's lease every d (renewEvery in production).
func RenewEvery(t *Triage, d time.Duration) { t.renew = d }

// ErrLeaseLost is the error of a round whose lease another holder took over.
var ErrLeaseLost = errLeaseLost

var Due = (*Triage).due
var Sort = (*Triage).sort

// WindowDone is closed when t's latest window run ends.
func WindowDone(t *Triage) <-chan struct{} {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	return t.win.done
}
