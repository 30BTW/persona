package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestManagerOwnerBindingsCRUDAndAudit(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	issuer := "synthetic-hub-authority"

	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "assistant", Role: "manager", Name: "Built-in assistant"}, "mgr-hash-1"); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "mgr-2", Role: "manager", Name: "Second assistant"}, "mgr-hash-2"); err != nil {
		t.Fatal(err)
	}

	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "Create owner A")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "Create owner B")
	if err != nil {
		t.Fatal(err)
	}

	// Unbound manager returns nil binding and Verify returns false.
	got, err := d.ManagerOwnerBindingByID(ctx, issuer, "assistant")
	if err != nil || got != nil {
		t.Fatalf("unbound ManagerOwnerBindingByID = (%v, %v), want (nil, nil)", got, err)
	}
	if _, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subA.Subject); err != nil || ok {
		t.Fatalf("unbound VerifyManagerOwnerBinding = (%v, %v), want (false, nil)", ok, err)
	}

	// Missing reason or unknown manager fails.
	if _, err := d.BindManagerOwner(ctx, issuer, "assistant", subA.Subject, "admin-1", "  ", 0); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("blank reason err = %v, want ErrEnrollmentConflict", err)
	}
	if _, err := d.BindManagerOwner(ctx, issuer, "unknown-mgr", subA.Subject, "admin-1", "bind", 0); err == nil {
		t.Fatal("expected unknown manager bind to fail")
	}

	// Initial bind succeeds at revision 1.
	b, err := d.BindManagerOwner(ctx, issuer, "assistant", subA.Subject, "admin-1", "Initial binding", 0)
	if err != nil {
		t.Fatal(err)
	}
	if b.ManagerID != "assistant" || b.Subject != subA.Subject || b.Revision != 1 || b.BoundBy != "admin-1" {
		t.Fatalf("unexpected initial binding: %+v", b)
	}
	if rev, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subA.Subject); err != nil || !ok || rev != 1 {
		t.Fatalf("VerifyManagerOwnerBinding A = (%d, %v, %v), want (1, true, nil)", rev, ok, err)
	}
	if _, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subB.Subject); err != nil || ok {
		t.Fatalf("VerifyManagerOwnerBinding B = (%v, %v), want (false, nil)", ok, err)
	}

	// Stale expected_revision conflicts.
	if _, err := d.BindManagerOwner(ctx, issuer, "assistant", subB.Subject, "admin-1", "Rebind stale", 0); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("stale rebind err = %v, want ErrEnrollmentConflict", err)
	}

	// Confirming same subject is an audited no-op keeping revision 1.
	confirmed, err := d.BindManagerOwner(ctx, issuer, "assistant", subA.Subject, "admin-1", "Confirm binding", 1)
	if err != nil || confirmed.Revision != 1 || confirmed.Subject != subA.Subject {
		t.Fatalf("confirm binding = (%+v, %v)", confirmed, err)
	}

	// Rebinding to subB advances revision to 2 and live-switches verification.
	rebound, err := d.BindManagerOwner(ctx, issuer, "assistant", subB.Subject, "admin-2", "Transfer manager", 1)
	if err != nil || rebound.Revision != 2 || rebound.Subject != subB.Subject {
		t.Fatalf("rebound = (%+v, %v)", rebound, err)
	}
	if _, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subA.Subject); err != nil || ok {
		t.Fatalf("old owner A still verified after rebind: ok=%v err=%v", ok, err)
	}
	if rev, ok, err := d.VerifyManagerOwnerBinding(ctx, issuer, "assistant", subB.Subject); err != nil || !ok || rev != 2 {
		t.Fatalf("new owner B verify = (%d, %v, %v), want (2, true, nil)", rev, ok, err)
	}

	// List bindings returns current rows for issuer.
	list, err := d.ManagerOwnerBindings(ctx, issuer)
	if err != nil || len(list) != 1 || list[0].ManagerID != "assistant" || list[0].Subject != subB.Subject {
		t.Fatalf("ManagerOwnerBindings = (%+v, %v)", list, err)
	}

	// Unbind requires matching revision and removes binding + writes audit.
	if _, err := d.UnbindManagerOwner(ctx, issuer, "assistant", "admin-2", "Unbind stale", 1); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("stale unbind err = %v, want ErrEnrollmentConflict", err)
	}
	if _, err := d.UnbindManagerOwner(ctx, issuer, "assistant", "admin-2", "Temporary unbind", 2); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ManagerOwnerBindingByID(ctx, issuer, "assistant"); err != nil || got != nil {
		t.Fatalf("after unbind got (%v, %v), want (nil, nil)", got, err)
	}

	// Deleting a manager from bus_identities retires its owner binding automatically.
	if _, err := d.BindManagerOwner(ctx, issuer, "mgr-2", subA.Subject, "admin-1", "Bind mgr-2", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DeleteBusIdentity(ctx, "mgr-2"); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ManagerOwnerBindingByID(ctx, issuer, "mgr-2"); err != nil || got != nil {
		t.Fatalf("deleted manager binding remained: (%v, %v)", got, err)
	}

	// Audit table captured every transition.
	audits, err := d.ManagerOwnerBindingAudits(ctx, issuer, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	if len(audits) != 4 {
		t.Fatalf("assistant audit count = %d, want 4 (%+v)", len(audits), audits)
	}
	mgr2Audits, err := d.ManagerOwnerBindingAudits(ctx, issuer, "mgr-2")
	if err != nil || len(mgr2Audits) != 2 || mgr2Audits[0].Action != "manager_removed" {
		t.Fatalf("mgr-2 audits = (%+v, %v), want manager_removed latest", mgr2Audits, err)
	}
}

func TestOwnerSubjectActiveCredentialsAndManagerHandle(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	issuer := "synthetic-hub-authority"

	if err := d.SaveBusIdentity(ctx, BusIdentity{ID: "assistant", Role: "manager", Name: "Assistant"}, "mgr-hash-handle"); err != nil {
		t.Fatal(err)
	}
	h1, err := d.EnsureManagerShareHandle(ctx, "assistant")
	if err != nil || len(h1) != 16 {
		t.Fatalf("EnsureManagerShareHandle = (%d bytes, %v)", len(h1), err)
	}
	h2, err := d.EnsureManagerShareHandle(ctx, "assistant")
	if err != nil || string(h1) != string(h2) {
		t.Fatalf("EnsureManagerShareHandle not idempotent: %x vs %x, err=%v", h1, h2, err)
	}
	if mgr, err := d.ShareManagerByHandle(ctx, h1); err != nil || mgr != "assistant" {
		t.Fatalf("ShareManagerByHandle = (%q, %v), want assistant", mgr, err)
	}

	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "create A")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "create B")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, tc := range []struct {
		id, hash, subject string
		revoke            bool
	}{
		{"cred-a1", "hash-a1", subA.Subject, false},
		{"cred-a2", "hash-a2", subA.Subject, true},
		{"cred-b1", "hash-b1", subB.Subject, false},
	} {
		if err := d.CreateDeviceToken(ctx, DeviceToken{ID: tc.id, Name: tc.id, Kind: "phone", Role: "full", CreatedAt: now}, tc.hash); err != nil {
			t.Fatal(err)
		}
		if _, err := d.EnrollOwner(ctx, issuer, tc.id, tc.subject, "admin-1", "enroll", 0); err != nil {
			t.Fatal(err)
		}
		if tc.revoke {
			if _, err := d.WithdrawOwner(ctx, issuer, tc.id, "admin-1", "withdraw", 1); err != nil {
				t.Fatal(err)
			}
		}
	}

	credsA, err := d.OwnerSubjectActiveCredentials(ctx, issuer, subA.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if len(credsA) != 1 || credsA[0] != "cred-a1" {
		t.Fatalf("OwnerSubjectActiveCredentials(A) = %v, want [cred-a1]", credsA)
	}
	credsB, err := d.OwnerSubjectActiveCredentials(ctx, issuer, subB.Subject)
	if err != nil || len(credsB) != 1 || credsB[0] != "cred-b1" {
		t.Fatalf("OwnerSubjectActiveCredentials(B) = %v, want [cred-b1]", credsB)
	}
}
