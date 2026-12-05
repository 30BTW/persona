package db

import (
	"context"
	"crypto/rand"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func startWebBundleReview(ctx context.Context, tx pgx.Tx, p webBundlePage, machine wireids.MachineID, out *extwire.WebBundleOwnerReply) error {
	if machine == "" {
		return ErrWebBundleStale
	}
	if err := p.loadContents(ctx, tx); err != nil {
		return err
	}
	var sessionRandom [10]byte
	rand.Read(sessionRandom[:])
	job := extwire.WebBundleReviewJob{
		Binding: extwire.WebBundleReviewBinding{
			Identity: p.snapshot.Identity, ActivationID: p.ActivationID, Digest: p.snapshot.Digest,
			JobID: extwire.WebBundleReviewJobID(rand.Text()), MachineID: machine, SessionID: extwire.WebBundleReviewSessionID(sessionRandom),
			RunID: extwire.WebBundleReviewRunID(rand.Text()),
		},
		ExpiresAt: time.Now().Add(extwire.WebBundleReviewTimeout),
	}
	if _, err := tx.Exec(ctx, `UPDATE web_bundle_pages SET review_job=$2 WHERE activation_id=$1`, p.ActivationID, job); err != nil {
		return err
	}
	out.Run = &extwire.WebBundleReviewRun{Job: job, Snapshot: p.snapshot}
	out.Status.ReviewJobID, out.Status.ReviewExpiresAt = job.Binding.JobID, job.ExpiresAt
	return nil
}

func (p *webBundlePage) loadContents(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, `SELECT contents FROM web_bundle_pages WHERE activation_id=$1`, p.ActivationID).Scan(&p.snapshot.Contents)
}

// FinishWebBundleReview appends exactly one receipt from the bound job. Its
// scope and snapshot facts are copied from the locked page, never the result.
func (d *DB) FinishWebBundleReview(ctx context.Context, c extwire.WebBundleReviewCompletion) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockWebBundleSubject(ctx, tx, c.Binding.Identity.Owner); err != nil {
			return err
		}
		p, err := lockWebBundlePage(ctx, tx, c.Binding.Identity.PageSnapshotRef, true)
		if err != nil {
			return err
		}
		if p.job == nil || p.job.Binding != c.Binding {
			return ErrWebBundleStale
		}
		r := c.Result
		if r.Verdict == extwire.WebBundlePass {
			if err := p.loadContents(ctx, tx); err != nil {
				return err
			}
		}
		switch {
		case !p.job.ExpiresAt.After(time.Now()):
			r = extwire.IncompleteWebBundleReview(extwire.ReviewTimeout)
		case r.Verdict == extwire.WebBundlePass && p.snapshot.EvidenceTooLarge:
			r = extwire.IncompleteWebBundleReview(extwire.ReviewTruncated)
		case r.Verdict == extwire.WebBundlePass && !p.snapshot.CompleteFiles():
			r = extwire.IncompleteWebBundleReview(extwire.ReviewMissing)
		case !r.Valid():
			r = extwire.IncompleteWebBundleReview(extwire.ReviewTruncated)
		}
		r.Summary = extwire.PlainWebBundleText(r.Summary)
		for i := range r.Findings {
			r.Findings[i] = extwire.PlainWebBundleText(r.Findings[i])
		}
		if !r.Valid() {
			r = extwire.IncompleteWebBundleReview(extwire.ReviewTruncated)
		}
		s, b := p.snapshot, p.job.Binding
		if _, err := tx.Exec(ctx, `INSERT INTO web_bundle_reviews(receipt_id,owner,manager,install_id,extension_id,page_id,
			activation_id,digest_d,tier,action_contract,backend_artifact_digest,job_id,machine_id,session_id,run_id,verdict,summary,findings,failure)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`, rand.Text(),
			s.Identity.Owner, s.Identity.Manager, s.Identity.InstallID, s.Identity.ExtensionID, s.Identity.PageID, p.ActivationID,
			s.Digest, s.Tier, s.ActionContract, s.BackendArtifactDigest, b.JobID, b.MachineID, b.SessionID, b.RunID,
			r.Verdict, r.Summary, r.Findings, r.Failure); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE web_bundle_pages SET review_job=NULL WHERE activation_id=$1`, p.ActivationID)
		return err
	})
}
