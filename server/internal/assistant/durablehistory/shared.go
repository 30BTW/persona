package durablehistory

// searchKey is one conversation as durable history keys it: the machine and the session. It has the shape of the root
// package's searchKey (now in the root's logicalhistory_compat.go), which keyed the book before it moved here.
type searchKey struct{ machine, session string }

// intValue is *p, or zero for nil (the root package's intValue, logicalhistory_compat.go).
func intValue(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
