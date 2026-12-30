package entry

import "strings"

const beforeWrongStatus = "wrong_status:"

// MarkWrong retires the entry and remembers the status that a right verdict
// should restore. An already retired entry keeps its original retirement.
func (e *Entry) MarkWrong(v Verdict) bool {
	wrong := len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong"
	if wrong && e.Status == Retired {
		return false
	}
	if !wrong {
		e.Verdicts = append(e.Verdicts, v)
	}
	if e.Status != Retired {
		e.Flags = append(e.Flags, beforeWrongStatus+string(e.Status))
		e.Status, e.StatusAt = Retired, v.At
	}
	e.Updated = v.At
	return true
}

// RestoreWrong reverses the retirement owned by the wrong verdict.
func (e *Entry) RestoreWrong(v Verdict) bool {
	changed := len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong"
	for i, flag := range e.Flags {
		if status, ok := strings.CutPrefix(flag, beforeWrongStatus); ok {
			e.Status, e.StatusAt = Status(status), v.At
			e.Flags = append(e.Flags[:i], e.Flags[i+1:]...)
			changed = true
			break
		}
	}
	if !changed {
		return false
	}
	e.Verdicts = append(e.Verdicts, v)
	e.Updated = v.At
	return true
}
