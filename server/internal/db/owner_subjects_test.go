package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOwnerEnrollmentAndRevocationFence(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	subject, err := d.CreateOwnerSubject(ctx, "synthetic-authority", "Synthetic owner", "synthetic-admin", "Synthetic acceptance")
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.CreateOwnerSubject(ctx, "synthetic-authority", "Other owner", "synthetic-admin", "Synthetic acceptance")
	if err != nil {
		t.Fatal(err)
	}
	id := "synthetic-owner-credential"
	if err := d.CreateDeviceToken(ctx, DeviceToken{ID: id, Name: "Synthetic device", Role: "full", Kind: "web"}, "synthetic-owner-hash"); err != nil {
		t.Fatal(err)
	}
	bound, err := d.EnrollOwner(ctx, "synthetic-authority", id, subject.Subject, "synthetic-admin", "Synthetic enrollment", 0)
	if err != nil || bound.Revision != 1 {
		t.Fatalf("enroll: %+v %v", bound, err)
	}
	if _, err := d.EnrollOwner(ctx, "synthetic-authority", id, other.Subject, "synthetic-admin", "Reassignment denied", 1); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatalf("reassigned: %v", err)
	}
	admission, release, err := d.AdmitOwner(ctx, "synthetic-authority", "synthetic-owner-hash")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if admission.Subject == nil || *admission.Subject != subject.Subject {
		t.Fatal("wrong subject")
	}
	revokeCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_, err = d.RevokeDeviceToken(revokeCtx, id)
	cancel()
	if err == nil {
		t.Fatal("revocation bypassed admission lock")
	}
	release()
	if ok, err := d.RevokeDeviceToken(ctx, id); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	retired, err := d.OwnerBinding(ctx, "synthetic-authority", id)
	if err != nil || !retired.Revoked || retired.Revision != 2 {
		t.Fatalf("retirement: %+v %v", retired, err)
	}
	if _, _, err := d.AdmitOwner(ctx, "synthetic-authority", "synthetic-owner-hash"); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatal("revoked admission succeeded")
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM owner_enrollment_audit WHERE credential_id=$1 AND action='credential_revoked'`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("audit: %d %v", count, err)
	}
}
func TestOwnerSubjectsAreAuthorityScoped(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	s, err := d.CreateOwnerSubject(ctx, "issuer-a", "Synthetic owner", "synthetic-admin", "Synthetic acceptance")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"web", "watch", "link"} {
		id := "synthetic-authority-" + kind
		role := "full"
		if kind == "watch" {
			role = "answer"
		}
		if kind == "link" {
			role = "link"
		}
		if err := d.CreateDeviceToken(ctx, DeviceToken{ID: id, Kind: kind, Role: role}, id+"-hash"); err != nil {
			t.Fatal(err)
		}
		if _, err := d.EnrollOwner(ctx, "issuer-b", id, s.Subject, "synthetic-admin", "Wrong authority", 0); !errors.Is(err, ErrEnrollmentConflict) {
			t.Fatalf("cross authority: %v", err)
		}
		_, err = d.EnrollOwner(ctx, "issuer-a", id, s.Subject, "synthetic-admin", "Synthetic enrollment", 0)
		if kind == "web" && err != nil {
			t.Fatal(err)
		}
		if kind != "web" && !errors.Is(err, ErrEnrollmentConflict) {
			t.Fatalf("enrolled %s", kind)
		}
	}
}
func TestOwnerWithdrawalAndSameSubjectDevices(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	s, err := d.CreateOwnerSubject(ctx, "withdrawal-authority", "Synthetic owner", "synthetic-admin", "Synthetic acceptance")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"synthetic-device-a", "synthetic-device-b"} {
		if err := d.CreateDeviceToken(ctx, DeviceToken{ID: id, Kind: "ios", Role: "full"}, id+"-hash"); err != nil {
			t.Fatal(err)
		}
		if _, err := d.EnrollOwner(ctx, "withdrawal-authority", id, s.Subject, "synthetic-admin", "Synthetic enrollment", 0); err != nil {
			t.Fatal(err)
		}
	}
	b, err := d.WithdrawOwner(ctx, "withdrawal-authority", "synthetic-device-a", "synthetic-admin", "Synthetic withdrawal", 1)
	if err != nil || !b.Revoked || b.Revision != 2 {
		t.Fatalf("withdrawal: %+v %v", b, err)
	}
	if _, err := d.EnrollOwner(ctx, "withdrawal-authority", "synthetic-device-a", s.Subject, "synthetic-admin", "No revival", 2); !errors.Is(err, ErrEnrollmentConflict) {
		t.Fatal("revived binding")
	}
	_, release, err := d.AdmitOwner(ctx, "withdrawal-authority", "synthetic-device-b-hash")
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestOwnerBindingsBatchAndEligibility(t *testing.T) {
	for _, tc := range []struct {
		role, kind string
		want       bool
	}{
		{"full", "phone", true},
		{"full", "ios", true},
		{"full", "web", true},
		{"full", "other", true},
		{"answer", "watch", false},
		{"link", "link", false},
		{"readonly", "readonly", false},
		{"scoped", "web", false},
		{"full", "link", false},
		{"full", "peer", false},
		{"full", "extension", false},
		{"full", "pair", false},
		{"full", "master", false},
		{"full", "manager", false},
	} {
		if got := OrdinaryOwnerCredential(tc.role, tc.kind); got != tc.want {
			t.Errorf("OrdinaryOwnerCredential(%q, %q) = %v, want %v", tc.role, tc.kind, got, tc.want)
		}
	}

	d := open(t)
	ctx := context.Background()
	subA, err := d.CreateOwnerSubject(ctx, "batch-issuer-a", "Owner A", "synthetic-admin", "Synthetic acceptance")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := d.CreateOwnerSubject(ctx, "batch-issuer-b", "Owner B", "synthetic-admin", "Synthetic acceptance")
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []DeviceToken{
		{ID: "batch-enrolled", Name: "Phone", Role: "full", Kind: "phone"},
		{ID: "batch-retired", Name: "Old phone", Role: "full", Kind: "phone"},
		{ID: "batch-other-issuer", Name: "Foreign phone", Role: "full", Kind: "phone"},
		{ID: "batch-unbound", Name: "Browser", Role: "full", Kind: "other"},
	} {
		if err := d.CreateDeviceToken(ctx, tok, tok.ID+"-hash"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.EnrollOwner(ctx, "batch-issuer-a", "batch-enrolled", subA.Subject, "synthetic-admin", "Enroll", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.EnrollOwner(ctx, "batch-issuer-a", "batch-retired", subA.Subject, "synthetic-admin", "Enroll", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.WithdrawOwner(ctx, "batch-issuer-a", "batch-retired", "synthetic-admin", "Withdraw", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.EnrollOwner(ctx, "batch-issuer-b", "batch-other-issuer", subB.Subject, "synthetic-admin", "Enroll other", 0); err != nil {
		t.Fatal(err)
	}

	rows, err := d.OwnerBindings(ctx, "batch-issuer-a")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]OwnerBinding{}
	for _, r := range rows {
		byID[r.CredentialID] = r
	}
	if b, ok := byID["batch-enrolled"]; !ok || b.Subject == nil || *b.Subject != subA.Subject || b.Revision != 1 || b.Revoked || b.Issuer != "batch-issuer-a" {
		t.Fatalf("enrolled binding mismatch: %+v", b)
	}
	if b, ok := byID["batch-retired"]; !ok || b.Subject == nil || *b.Subject != subA.Subject || b.Revision != 2 || !b.Revoked || b.Issuer != "batch-issuer-a" {
		t.Fatalf("retired binding mismatch: %+v", b)
	}
	if b, ok := byID["batch-other-issuer"]; !ok || b.Subject != nil || b.Revision != 0 || b.Issuer != "batch-issuer-b" {
		t.Fatalf("foreign-authority binding should hide foreign subject and keep issuer: %+v", b)
	}
	if _, ok := byID["batch-unbound"]; ok {
		t.Fatalf("unbound credential unexpectedly returned in OwnerBindings")
	}
}
