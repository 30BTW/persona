package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"pgregory.net/rapid"
)

func TestPrepareOverlayFlushRejectsProtectedKeys(t *testing.T) {
	forbidden := []string{
		ManagerWriterLeaseKey,
		TodoStagesKey,
		"hub.event_log",
		"codex_inventory/host",
		"health.items",
		"health.intake.water_reminder",
		"health.workout.receipt.r-1",
	}
	for _, key := range forbidden {
		if ops, err := prepareOverlayFlush([]SettingOverlayOp{{Key: key, Value: []byte(`"v"`)}}); err == nil {
			t.Fatalf("prepareOverlayFlush(put %q) succeeded with %+v, want error", key, ops)
		}
		if ops, err := prepareOverlayFlush([]SettingOverlayOp{{Key: key, Delete: true}}); err == nil {
			t.Fatalf("prepareOverlayFlush(delete %q) succeeded with %+v, want error", key, ops)
		}
	}

	ops, err := prepareOverlayFlush([]SettingOverlayOp{
		{Key: "stagea.b", Value: []byte(`"two"`)},
		{Key: "stagea.a", Value: []byte(`"one"`)},
	})
	if err != nil {
		t.Fatalf("prepareOverlayFlush(valid) error: %v", err)
	}
	if len(ops) != 2 || ops[0].Key != "stagea.a" || ops[1].Key != "stagea.b" {
		t.Fatalf("prepareOverlayFlush(valid) = %+v, want sorted [stagea.a, stagea.b]", ops)
	}
}

func TestConfirmManagerWriterLeaseSignalsSpendCapRenewal(t *testing.T) {
	acquiredAt := "2026-12-28 19:00:00+00"
	confirmedExpires := "2026-12-28 19:05:00+00"

	d := openWriteTestDB(t, false, func(backend *pgproto3.Backend) {
		txStatus := byte('I')
		for {
			q := readWriteTestQuery(backend)
			if q == "" {
				return
			}
			upper := strings.ToUpper(strings.TrimSpace(q))
			switch {
			case strings.HasPrefix(upper, "BEGIN"):
				txStatus = 'T'
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
			case strings.HasPrefix(upper, "COMMIT"):
				txStatus = 'I'
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("COMMIT")})
			case strings.HasPrefix(upper, "ROLLBACK"):
				txStatus = 'I'
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("ROLLBACK")})
			case strings.Contains(q, "FROM settings") && strings.Contains(q, "FOR UPDATE"):
				backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
					{Name: []byte("epoch"), DataTypeOID: 20, DataTypeSize: 8},
				}})
				backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("2")}})
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			case strings.Contains(q, "SELECT acquired_at") && strings.Contains(q, managerWriterLeasesTable):
				backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
					{Name: []byte("acquired_at"), DataTypeOID: 1184, DataTypeSize: 8},
				}})
				backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(acquiredAt)}})
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			case strings.Contains(q, "UPDATE "+managerWriterLeasesTable) && strings.Contains(q, "RETURNING expires_at"):
				backend.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
					{Name: []byte("expires_at"), DataTypeOID: 1184, DataTypeSize: 8},
				}})
				backend.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(confirmedExpires)}})
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("UPDATE 1")})
			default:
				backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("INSERT 0 1")})
			}
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: txStatus})
			if backend.Flush() != nil {
				return
			}
		}
	})
	d.sets = ManagerSet

	lease := &ManagerWriterLease{
		Holder:    "mgr-confirm-signal",
		Token:     "tok-1",
		Epoch:     3,
		ExpiresAt: time.Date(2026, 12, 28, 19, 1, 0, 0, time.UTC),
		Probation: true,
	}
	d.SetWriterLease(lease)

	epoch, _, expires, renewed := d.SpendCapWriter()
	if epoch != 3 || !expires.IsZero() {
		t.Fatalf("SpendCapWriter during probation = (epoch=%d, expires=%v), want (3, zero)", epoch, expires)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.ConfirmManagerWriterLease(ctx, lease, nil); err != nil {
		t.Fatalf("ConfirmManagerWriterLease: %v", err)
	}

	select {
	case <-renewed:
	default:
		t.Fatal("ConfirmManagerWriterLease did not signal SpendCapWriter renewed channel after clearing probation")
	}

	epochAfter, _, expiresAfter, _ := d.SpendCapWriter()
	if epochAfter != 3 || expiresAfter.IsZero() {
		t.Fatalf("SpendCapWriter after confirm = (epoch=%d, expires=%v), want (3, non-zero)", epochAfter, expiresAfter)
	}
}

func TestRapidPrepareOverlayFlushForbiddenKeyInvariant(t *testing.T) {
	allKeys := []string{
		"",
		ManagerWriterLeaseKey,
		TodoStagesKey,
		"hub.event_log",
		"codex_inventory/host",
		"health.items",
		"health.intake.water_reminder",
		"health.intake.water_import",
		"health.archive",
		"health.offline_cache",
		"health.training_chat",
		"health.main_chat",
		"health.workout.receipt.r1",
		"stagea.alpha",
		"stagea.beta",
		"stagea.gamma",
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 10).Draw(rt, "n")
		ops := make([]SettingOverlayOp, 0, n)
		hasForbidden := false
		for range n {
			key := rapid.SampledFrom(allKeys).Draw(rt, "key")
			del := rapid.Bool().Draw(rt, "del")
			minRev := rapid.Int64Range(0, 5).Draw(rt, "minRev")
			extra := rapid.Int64Range(0, 5).Draw(rt, "extra")
			if key != "" && (key == ManagerWriterLeaseKey || key == TodoStagesKey || isHubKey(key) || HealthSettingProtected(key)) {
				hasForbidden = true
			}
			op := SettingOverlayOp{
				Key:         key,
				Delete:      del,
				MinRevision: minRev,
				ExtraBumps:  extra,
			}
			if !del {
				op.Value = []byte(`"ok"`)
			}
			ops = append(ops, op)
		}

		prepared, err := prepareOverlayFlush(ops)
		if hasForbidden {
			if err == nil {
				rt.Fatalf("prepareOverlayFlush accepted forbidden key in %+v -> %+v", ops, prepared)
			}
			return
		}
		if err != nil {
			rt.Fatalf("prepareOverlayFlush rejected valid ops %+v: %v", ops, err)
		}
		for i, op := range prepared {
			if op.Key == "" || op.Key == ManagerWriterLeaseKey || op.Key == TodoStagesKey || isHubKey(op.Key) || HealthSettingProtected(op.Key) {
				rt.Fatalf("forbidden key leaked into prepared ops: %+v", op)
			}
			if i > 0 && prepared[i-1].Key >= op.Key {
				rt.Fatalf("prepared ops not strictly sorted: %+v", prepared)
			}
		}
	})
}
