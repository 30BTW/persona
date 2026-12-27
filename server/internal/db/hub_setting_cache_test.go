package db

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

func TestHubSettingSlowRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache hubSettingCache
		var calls atomic.Int32
		release := make(chan struct{})
		load := func(ctx context.Context, key string) ([]byte, error) {
			calls.Add(1)
			select {
			case <-release:
				return []byte("42"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		leader, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := make(chan error, 1)
		go func() { _, err := cache.read(leader, "key", load); first <- err }()
		synctest.Wait()
		for range 32 {
			go func() {
				raw, err := cache.read(t.Context(), "key", load)
				if err != nil || string(raw) != "42" {
					t.Errorf("read %q, %v", raw, err)
					return
				}
				raw[0] = '0'
			}()
		}
		synctest.Wait()
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("leader returned %v", err)
		}
		close(release)
		synctest.Wait()
		raw, err := cache.read(t.Context(), "key", load)
		if err != nil || string(raw) != "42" || calls.Load() != 1 {
			t.Fatalf("cached %q, %v after %d queries", raw, err, calls.Load())
		}
	})
}

func TestHubSettingExpiryAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var cache hubSettingCache
		calls := 0
		load := func(ctx context.Context, key string) ([]byte, error) {
			calls++
			switch calls {
			case 1:
				<-ctx.Done()
				return nil, ctx.Err()
			case 2:
				return nil, nil
			case 3:
				return []byte("null"), nil
			default:
				return []byte("true"), nil
			}
		}
		if _, err := cache.read(t.Context(), "key", load); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("slow read returned %v", err)
		}
		for i, want := range []string{"", "null", "true"} {
			for range 2 {
				raw, err := cache.read(t.Context(), "key", load)
				if err != nil || string(raw) != want || calls != i+2 {
					t.Fatalf("read %q, %v after %d queries, want %q after %d", raw, err, calls, want, i+2)
				}
			}
			<-time.After(hubSettingTTL)
		}
	})
}

func TestHubSettingWriteDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c hubSettingCache
		release := make(chan struct{})
		go func() {
			_, _ = c.read(t.Context(), "key", func(context.Context, string) ([]byte, error) {
				<-release
				return []byte("1"), nil
			})
		}()
		synctest.Wait()
		c.invalidate("key")
		calls := 0
		load := func(context.Context, string) ([]byte, error) { calls++; return []byte("2"), nil }
		check := func() {
			raw, err := c.read(t.Context(), "key", load)
			if err != nil || string(raw) != "2" || calls != 1 {
				t.Fatalf("read %q, %v after %d new queries", raw, err, calls)
			}
		}
		check()
		close(release)
		synctest.Wait()
		check()
	})
}

// Exercise the production read and mutation methods against a single synthetic row.
func TestHubSettingMutationInvalidation(t *testing.T) {
	var reads atomic.Int32
	var value atomic.Int32
	d := openWriteTestDB(t, false, func(b *pgproto3.Backend) {
		status := byte('I')
		for q := readWriteTestQuery(b); q != ""; q = readWriteTestQuery(b) {
			tag := "SELECT 1"
			switch {
			case q == "begin":
				status = 'T'
				tag = "BEGIN"
			case q == "commit":
				status = 'I'
				tag = "COMMIT"
			case strings.HasPrefix(q, "INSERT INTO hub_settings"):
				value.Add(1)
				tag = "INSERT 0 1"
			case strings.HasPrefix(q, "SELECT value FROM hub_settings"), strings.HasPrefix(q, "DELETE FROM hub_settings"):
				b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("value"), DataTypeOID: 3802, DataTypeSize: -1}}})
				if v := value.Load(); v != 0 {
					b.Send(&pgproto3.DataRow{Values: [][]byte{{byte('0' + v)}}})
				}
				if strings.HasPrefix(q, "DELETE") {
					value.Store(0)
					tag = "DELETE 1"
				} else {
					reads.Add(1)
				}
			default:
				t.Errorf("unexpected query %q", q)
				return
			}
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
			b.Send(&pgproto3.ReadyForQuery{TxStatus: status})
			if b.Flush() != nil {
				return
			}
		}
	})
	d.sets = HubSet
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const key = "example.setting"
	check := func(want int, queries int32) {
		t.Helper()
		for range 2 {
			var got int
			ok, err := d.Setting(ctx, key, &got)
			if err != nil || ok != (want != 0) || got != want || reads.Load() != queries {
				t.Fatalf("got %d, found %v, error %v after %d queries, want %d after %d", got, ok, err, reads.Load(), want, queries)
			}
		}
	}
	check(0, 1)
	for i := 1; i <= 2; i++ {
		if err := d.PutSetting(ctx, key, i); err != nil {
			t.Fatal(err)
		}
		check(i, int32(i+1))
	}
	if err := d.PutSettings(ctx, map[string]any{key: 3}); err != nil {
		t.Fatal(err)
	}
	check(3, 4)
	var taken int
	if ok, err := d.TakeSetting(ctx, key, &taken); err != nil || !ok || taken != 3 {
		t.Fatalf("take returned %d, %v, %v", taken, ok, err)
	}
	check(0, 5)
}
