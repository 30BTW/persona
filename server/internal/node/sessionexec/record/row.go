package record

// row is one session's record: eleven groups of fields, each of which only its own file changes (archguard's
// TestSessionRecordGroups). A row in the store is never changed in place, nor is anything it points to: a write
// replaces the value, so what an earlier read or a write on its way to the hub still holds stays as it was.
type row struct {
	launch  launchFields
	lineage lineageFields
	pane    paneFields
	run     runFields
	access  accessFields
	model   modelFields
	mode    modeFields
	send    sendFields
	segment segmentFields
	rewind  rewindFields
	compact compactFields
}

// clone returns v with its own copy of everything it points to. The identity of the pane's run is kept: it is compared,
// never read through.
func (v row) clone() row {
	v.launch = v.launch.clone()
	v.pane = v.pane.clone()
	v.run = v.run.clone()
	v.access = v.access.clone()
	v.model = v.model.clone()
	v.mode = v.mode.clone()
	v.send = v.send.clone()
	v.segment = v.segment.clone()
	v.rewind = v.rewind.clone()
	v.compact = v.compact.clone()
	return v
}
