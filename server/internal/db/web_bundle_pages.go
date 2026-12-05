package db

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	ErrWebBundleNotFound = errors.New("custom Web page not found")
	ErrWebBundleStale    = errors.New("custom Web page changed")
	ErrWebBundleNoPass   = errors.New("custom Web page needs a passing review")
)

const webBundlePageKey = `owner=$1 AND manager=$2 AND extension_id=$3 AND page_id=$4`

func webBundlePageArgs(ref extwire.PageSnapshotRef) []any {
	return []any{ref.Owner, ref.Manager, ref.ExtensionID, ref.PageID}
}

type webBundlePage struct {
	extwire.PageSnapshotActivation
	snapshot extwire.PageSnapshot
	job      *extwire.WebBundleReviewJob
}

// Every write to the current review or grant takes the same page row lock.
// Reads take a shared lock to project a coherent snapshot, receipt and grant.
func lockWebBundlePage(ctx context.Context, tx pgx.Tx, ref extwire.PageSnapshotRef, write bool) (webBundlePage, error) {
	lock := ` FOR SHARE`
	if write {
		lock = ` FOR UPDATE`
	}
	var p webBundlePage
	err := tx.QueryRow(ctx, `SELECT activation_id,page_revision,snapshot,review_job FROM web_bundle_pages WHERE `+
		webBundlePageKey+lock, webBundlePageArgs(ref)...).Scan(&p.ActivationID, &p.PageRevision, &p.snapshot, &p.job)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrWebBundleNotFound
	}
	return p, err
}

// Replacing a sealed snapshot retires the old activation and retains its
// receipt and grant as history, even when a previous digest returns.
func writeWebBundleSnapshot(ctx context.Context, tx pgx.Tx, snapshot extwire.PageSnapshot, previous extwire.WebBundleActivationID) (next webBundlePage, revoked extwire.WebBundleGrantID, err error) {
	next.PageSnapshotActivation = extwire.PageSnapshotActivation{ActivationID: extwire.WebBundleActivationID(rand.Text()), PageRevision: extwire.PageRevision(rand.Text())}
	contents := snapshot.Contents
	if contents == nil {
		contents = map[string][]byte{}
	}
	snapshot.Contents = nil // ordinary status and use checks read only the manifest
	next.snapshot = snapshot
	args := append(webBundlePageArgs(snapshot.Identity.PageSnapshotRef), next.ActivationID, next.PageRevision, snapshot, contents)
	if previous == "" {
		tag, err := tx.Exec(ctx, `INSERT INTO web_bundle_pages(owner,manager,extension_id,page_id,activation_id,page_revision,snapshot,contents)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (owner,manager,extension_id,page_id) DO NOTHING`, args...)
		if err == nil && tag.RowsAffected() != 1 {
			err = ErrWebBundleStale
		}
		return next, "", err
	}
	tag, err := tx.Exec(ctx, `UPDATE web_bundle_pages SET activation_id=$5,page_revision=$6,snapshot=$7,contents=$8,review_job=NULL WHERE `+
		webBundlePageKey+` AND activation_id=$9`, append(args, previous)...)
	if err != nil {
		return next, "", err
	}
	if tag.RowsAffected() != 1 {
		return next, "", ErrWebBundleStale
	}
	revoked, err = revokeWebBundleGrant(ctx, tx, previous)
	return next, revoked, err
}

func retireWebBundlePage(ctx context.Context, tx pgx.Tx, ref extwire.PageSnapshotRef, activation extwire.WebBundleActivationID) (extwire.WebBundleGrantID, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM web_bundle_pages WHERE `+webBundlePageKey+` AND activation_id=$5`,
		append(webBundlePageArgs(ref), activation)...)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", ErrWebBundleStale
	}
	return revokeWebBundleGrant(ctx, tx, activation)
}

// PruneWebBundleInstallation retires the verified manager's replaced pages
// across enrolled owners. The manager holds the registry's package operation
// lock while reporting the inventory so delayed events use the current package.
func (d *DB) PruneWebBundleInstallation(ctx context.Context, manager string, current extwire.WebBundleInstallation) (revoked []extwire.WebBundleGrantID, err error) {
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT activation_id,snapshot FROM web_bundle_pages
			WHERE manager=$1 AND extension_id=$2 ORDER BY owner,page_id FOR UPDATE`, manager, current.ExtensionID)
		if err != nil {
			return err
		}
		pages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (webBundlePage, error) {
			var p webBundlePage
			err := row.Scan(&p.ActivationID, &p.snapshot)
			return p, err
		})
		if err != nil {
			return err
		}
		for _, p := range pages {
			id := p.snapshot.Identity
			latest, present := current.Pages[id.PageID]
			if present && current.InstallID == id.InstallID && latest.Revision == p.snapshot.SourceRevision &&
				extwire.BoundWebBundleDigest(id, latest.Digest) == p.snapshot.Digest {
				continue
			}
			grant, err := retireWebBundlePage(ctx, tx, id.PageSnapshotRef, p.ActivationID)
			if err != nil {
				return err
			}
			if grant != "" {
				revoked = append(revoked, grant)
			}
		}
		return nil
	})
	return revoked, err
}

func (p webBundlePage) status(ctx context.Context, tx pgx.Tx) (extwire.WebBundleStatus, error) {
	s := p.snapshot
	out := extwire.WebBundleStatus{
		Identity: s.Identity, WebBundleIntent: extwire.WebBundleIntent{PageRevision: p.PageRevision, Digest: s.Digest},
		ActivationID: p.ActivationID, Entry: s.Entry,
		Tier: s.Tier, Publisher: extwire.PlainWebBundleText(s.Publisher), Files: s.Files, UpgradeDiff: s.UpgradeDiff,
		StaticScanSummary: s.StaticScanSummary, ActionContract: s.ActionContract, BackendArtifactDigest: s.BackendArtifactDigest,
		UpgradeActions: s.UpgradeActions,
	}
	if out.Publisher == "" {
		out.Publisher = "unsigned"
	}
	if p.job != nil && p.job.ExpiresAt.After(time.Now()) {
		out.ReviewJobID, out.ReviewExpiresAt = p.job.Binding.JobID, p.job.ExpiresAt
	}
	r := extwire.WebBundleReceipt{WebBundleReviewBinding: extwire.WebBundleReviewBinding{
		Identity: s.Identity, ActivationID: p.ActivationID, Digest: s.Digest,
	}}
	err := tx.QueryRow(ctx, `SELECT receipt_id,job_id,machine_id,session_id,run_id,verdict,summary,findings,failure,created_at
		FROM web_bundle_reviews WHERE activation_id=$1 AND owner=$2 AND manager=$3 AND install_id=$4 AND extension_id=$5
		AND page_id=$6 AND digest_d=$7 AND tier=$8 AND action_contract=$9 AND backend_artifact_digest=$10
		ORDER BY created_at DESC, receipt_id DESC LIMIT 1`, p.ActivationID, s.Identity.Owner, s.Identity.Manager,
		s.Identity.InstallID, s.Identity.ExtensionID, s.Identity.PageID, s.Digest, s.Tier, s.ActionContract, s.BackendArtifactDigest).
		Scan(&r.ID, &r.JobID, &r.MachineID, &r.SessionID, &r.RunID, &r.Verdict, &r.Summary, &r.Findings, &r.Failure, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Receipt = &r
	if r.Verdict != extwire.WebBundlePass {
		return out, nil
	}
	g := extwire.WebBundleGrant{WebBundleIntent: out.WebBundleIntent, ReceiptID: r.ID}
	err = tx.QueryRow(ctx, `SELECT id,owner_device,granted_at FROM web_bundle_grants
		WHERE activation_id=$1 AND page_revision=$2 AND receipt_id=$3 AND revoked_at IS NULL`,
		p.ActivationID, p.PageRevision, r.ID).Scan(&g.ID, &g.OwnerDevice, &g.GrantedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err == nil {
		out.Grant = &g
	}
	return out, err
}

func webBundleAvailability(s extwire.WebBundleStatus) extwire.WebBundleAvailability {
	if s.Receipt == nil || s.Receipt.Verdict != extwire.WebBundlePass {
		return extwire.WebBundleUnreviewed
	}
	if s.Grant == nil {
		return extwire.WebBundlePendingOwner
	}
	return extwire.WebBundleEnabled
}

const (
	webBundleHubSubject   = "hub:"
	webBundleNoEnrollment = `SELECT NOT EXISTS (SELECT 1 FROM owner_subjects WHERE issuer=$1)`
	webBundleLiveDevice   = `revoked_at IS NULL AND (expires_at IS NULL OR expires_at > clock_timestamp())`
)

// AdmitWebBundleOwner reads the live credential and binding before the Hub
// relays a request. An empty credential ID comes only from the Hub verifying
// its own token. A personal Hub admission has no enrollment revision.
func (d *DB) AdmitWebBundleOwner(ctx context.Context, issuer string, credential devicewire.CredentialID, tokenHash string) (devicewire.Caller, error) {
	caller := devicewire.Caller{Kind: devicewire.CallerKindDevice, Issuer: issuer, CredentialID: credential, AdmissionID: devicewire.AdmissionID(rand.Text())}
	if credential != "" {
		var role, kind string
		var subject *string
		var retired bool
		err := d.pool.QueryRow(ctx, `SELECT t.role,t.kind,b.subject::text,COALESCE(b.revision,0),b.retired_at IS NOT NULL
			FROM device_tokens t LEFT JOIN owner_bindings b ON b.credential_id=t.id AND b.issuer=$1
			WHERE t.id=$2 AND t.token_hash=$3 AND `+webBundleLiveDevice, issuer, credential, tokenHash).
			Scan(&role, &kind, &subject, &caller.BindingRevision, &retired)
		if err != nil || retired || !ordinaryOwnerCredential(role, kind) {
			return devicewire.Caller{}, ErrOwnerAdmission
		}
		if subject != nil {
			caller.OwnerSubject = *subject
			return caller, nil
		}
	}
	if err := requireWebBundleSingleOwner(d.pool.QueryRow(ctx, webBundleNoEnrollment, issuer)); err != nil {
		return devicewire.Caller{}, err
	}
	caller.OwnerSubject = webBundleHubSubject + issuer
	return caller, nil
}

func requireWebBundleSingleOwner(row pgx.Row) error {
	var single bool
	if err := row.Scan(&single); err != nil {
		return err
	}
	if !single {
		return ErrOwnerAdmission
	}
	return nil
}

// A Hub subject has no row to lock. SHARE conflicts with insertion of the
// first enrollment, including by older Hub code. Check with a fresh snapshot
// after acquiring the lock and keep it until the page transaction ends.
func lockWebBundleSubject(ctx context.Context, tx pgx.Tx, owner string) error {
	issuer, single := strings.CutPrefix(owner, webBundleHubSubject)
	if !single {
		return nil
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE owner_subjects IN SHARE MODE`); err != nil {
		return err
	}
	return requireWebBundleSingleOwner(tx.QueryRow(ctx, webBundleNoEnrollment, issuer))
}

// lockWebBundleOwner rechecks admission in the same transaction as the page
// operation. The Hub has already verified the bearer and pinned its identity.
func lockWebBundleOwner(ctx context.Context, tx pgx.Tx, caller devicewire.Caller, owner string) error {
	if caller.Kind != devicewire.CallerKindDevice || caller.AdmissionID == "" || caller.Issuer == "" || caller.OwnerSubject != owner {
		return ErrOwnerAdmission
	}
	single := owner == webBundleHubSubject+caller.Issuer
	if single {
		if caller.BindingRevision != 0 {
			return ErrOwnerAdmission
		}
		if err := lockWebBundleSubject(ctx, tx, owner); err != nil {
			return err
		}
		if caller.CredentialID == "" {
			return nil // The Hub token has no device row.
		}
	} else if caller.CredentialID == "" || caller.BindingRevision <= 0 {
		return ErrOwnerAdmission
	}
	var role, kind string
	// Check the expiry after locking, including when the lock waited on a writer.
	err := tx.QueryRow(ctx, `SELECT role,kind FROM (
		SELECT role,kind,revoked_at,expires_at FROM device_tokens WHERE id=$1 FOR SHARE
	) AS locked WHERE `+webBundleLiveDevice, caller.CredentialID).Scan(&role, &kind)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !ordinaryOwnerCredential(role, kind) {
		return ErrOwnerAdmission
	}
	if err != nil || single {
		return err
	}
	b, err := bindingIn(ctx, tx, caller.Issuer, string(caller.CredentialID))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (b.Subject == nil || *b.Subject != owner || b.Revoked || b.Revision != caller.BindingRevision) {
		return ErrOwnerAdmission
	}
	return err
}

// WebBundleOwnerCommand applies the owner's request to the current page. The
// caller, reference, operation and intent come from one Hub admission.
func (d *DB) WebBundleOwnerCommand(ctx context.Context, caller devicewire.Caller, ref extwire.PageSnapshotRef, current *extwire.PageSnapshot,
	op extwire.WebBundleOperation, intent extwire.WebBundleIntent, machine wireids.MachineID) (out extwire.WebBundleOwnerReply, revoked extwire.WebBundleGrantID, err error) {
	var decisionErr error
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockWebBundleOwner(ctx, tx, caller, ref.Owner); err != nil {
			return err
		}
		runtime := op == extwire.WebBundleServe || op == extwire.WebBundleInvoke
		p, err := lockWebBundlePage(ctx, tx, ref, !runtime)
		if runtime {
			if err != nil {
				return err
			}
			if op == extwire.WebBundleServe && p.snapshot.Digest != intent.Digest {
				return ErrWebBundleStale
			}
			status, err := p.status(ctx, tx)
			if err != nil {
				return err
			}
			if status.Grant == nil {
				return ErrWebBundleNoPass
			}
			out.Use = &extwire.WebBundleUse{Identity: status.Identity, SourceRevision: p.snapshot.SourceRevision, WebBundleInstance: status.Instance()}
			return nil
		}
		if err != nil && !errors.Is(err, ErrWebBundleNotFound) {
			return err
		}
		if current == nil {
			return ErrWebBundleNotFound
		}
		if current.Identity.PageSnapshotRef != ref || !current.Valid() {
			return ErrOwnerAdmission
		}
		if p.ActivationID == "" || p.snapshot.Identity != current.Identity || p.snapshot.Digest != current.Digest || p.snapshot.SourceRevision != current.SourceRevision {
			p, revoked, err = writeWebBundleSnapshot(ctx, tx, *current, p.ActivationID)
			if err != nil {
				return err
			}
		}
		implicitReview := op == extwire.WebBundleReview && intent == (extwire.WebBundleIntent{})
		if op != extwire.WebBundleQuery && !implicitReview && (p.PageRevision != intent.PageRevision || p.snapshot.Digest != intent.Digest) {
			decisionErr = ErrWebBundleStale
			return nil // Commit the current snapshot even when the owner's click was stale.
		}
		out.Status, err = p.status(ctx, tx)
		if err != nil {
			return err
		}
		switch op {
		case extwire.WebBundleQuery:
			return nil
		case extwire.WebBundleReview:
			if webBundleAvailability(out.Status) != extwire.WebBundleUnreviewed || out.Status.ReviewJobID != "" {
				return nil
			}
			return startWebBundleReview(ctx, tx, p, machine, &out)
		case extwire.WebBundleAuthorize:
			return authorizeWebBundle(ctx, tx, p.ActivationID, caller.CredentialID, &out.Status)
		case extwire.WebBundleRevoke:
			revoked, err = revokeWebBundleGrant(ctx, tx, p.ActivationID)
			if err != nil || revoked == "" {
				return err
			}
			// An authorize click captured before revocation cannot re-enable the page.
			out.Status.PageRevision = extwire.PageRevision(rand.Text())
			out.Status.Grant = nil
			_, err = tx.Exec(ctx, `UPDATE web_bundle_pages SET page_revision=$2 WHERE activation_id=$1`, p.ActivationID, out.Status.PageRevision)
			return err
		default:
			return ErrOwnerAdmission
		}
	})
	if err == nil {
		err = decisionErr
	}
	out.Status.State = webBundleAvailability(out.Status)
	return out, revoked, err
}

func authorizeWebBundle(ctx context.Context, tx pgx.Tx, activation extwire.WebBundleActivationID, device devicewire.CredentialID, status *extwire.WebBundleStatus) error {
	switch webBundleAvailability(*status) {
	case extwire.WebBundleEnabled:
		return nil
	case extwire.WebBundlePendingOwner:
	default:
		return ErrWebBundleNoPass
	}
	i := status.Identity
	g := extwire.WebBundleGrant{ID: extwire.WebBundleGrantID(rand.Text()), WebBundleIntent: status.WebBundleIntent, ReceiptID: status.Receipt.ID, OwnerDevice: wireids.DeviceID(device)}
	err := tx.QueryRow(ctx, `INSERT INTO web_bundle_grants(id,owner,manager,install_id,extension_id,page_id,activation_id,digest_d,receipt_id,owner_device,page_revision)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING granted_at`,
		g.ID, i.Owner, i.Manager, i.InstallID, i.ExtensionID, i.PageID, activation, g.Digest, g.ReceiptID, g.OwnerDevice, g.PageRevision).Scan(&g.GrantedAt)
	if err == nil {
		status.Grant = &g
	}
	return err
}

func revokeWebBundleGrant(ctx context.Context, tx pgx.Tx, activation extwire.WebBundleActivationID) (id extwire.WebBundleGrantID, err error) {
	err = tx.QueryRow(ctx, `UPDATE web_bundle_grants SET revoked_at=clock_timestamp()
		WHERE activation_id=$1 AND revoked_at IS NULL RETURNING id`, activation).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// CheckWebBundleUse checks a lease against the current page and its latest
// receipt. An old open instance or confirmation cannot use a subsequent grant.
func (d *DB) CheckWebBundleUse(ctx context.Context, use extwire.WebBundleUse) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockWebBundleSubject(ctx, tx, use.Identity.Owner); err != nil {
			return err
		}
		p, err := lockWebBundlePage(ctx, tx, use.Identity.PageSnapshotRef, false)
		if err != nil {
			return err
		}
		if p.snapshot.Identity != use.Identity || p.snapshot.SourceRevision != use.SourceRevision ||
			p.ActivationID != use.ActivationID || p.PageRevision != use.PageRevision || p.snapshot.Digest != use.Digest ||
			p.snapshot.BackendArtifactDigest != use.BackendArtifactDigest {
			return ErrWebBundleStale
		}
		status, err := p.status(ctx, tx)
		if err == nil && (status.Grant == nil || status.Grant.ID != use.GrantID) {
			return ErrWebBundleStale
		}
		return err
	})
}
