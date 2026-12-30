package briefs

import "slices"

// Clone returns a copy that shares nothing a caller can change with b; nil for nil.
func (b *TaskBrief) Clone() *TaskBrief {
	if b == nil {
		return nil
	}
	out := *b
	out.Request, out.EstimateEvidence = b.Request.clone(), ownCopy(b.EstimateEvidence)
	out.DoneWhen, out.OutOfBounds = slices.Clone(b.DoneWhen), slices.Clone(b.OutOfBounds)
	out.BoundaryConstraints = b.BoundaryConstraints.Clone()
	out.DistinctFrom = slices.Clone(b.DistinctFrom)
	out.RepositoryDuplicateWarnings = slices.Clone(b.RepositoryDuplicateWarnings)
	out.Log = slices.Clone(b.Log)
	for i := range out.Log {
		e := &out.Log[i]
		e.DoneWhen, e.Added, e.Dropped = slices.Clone(e.DoneWhen), slices.Clone(e.Added), slices.Clone(e.Dropped)
		e.Entries, e.SensitiveEntries = slices.Clone(e.Entries), slices.Clone(e.SensitiveEntries)
		e.EstimateEvidence, e.Approval = ownCopy(e.EstimateEvidence), e.Approval.clone()
	}
	if out.Result = ownCopy(b.Result); out.Result != nil {
		out.Result.AlsoDone, out.Result.Criteria = slices.Clone(b.Result.AlsoDone), slices.Clone(b.Result.Criteria)
		for i := range out.Result.Criteria {
			out.Result.Criteria[i].ChangedAt = ownCopy(out.Result.Criteria[i].ChangedAt)
		}
	}
	out.Criteria, out.EstimateEvidenceNow = slices.Clone(b.Criteria), ownCopy(b.EstimateEvidenceNow)
	out.EstimateDueToldAt, out.CompletionReported, out.Overdue = ownCopy(b.EstimateDueToldAt), ownCopy(b.CompletionReported), ownCopy(b.Overdue)
	return &out
}

func (r *BriefRequest) clone() *BriefRequest {
	out := ownCopy(r)
	if out != nil {
		out.Via = slices.Clone(r.Via)
	}
	return out
}

func ownCopy[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}
