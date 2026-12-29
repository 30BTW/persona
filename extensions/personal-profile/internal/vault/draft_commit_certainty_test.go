package vault

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"pgregory.net/rapid"
)

// TestCommitDraftPreWriteStoreRefusalsAreNotUncertain reproduces what happens
// when the vault version changes concurrently or the vault locks between
// loadDraft and store.Save: store.Save refuses the write before touching disk,
// so CommitDraft must return that error without wrapping ErrUncertain and
// without poisoning requestID in service.uncertain.
func TestCommitDraftPreWriteStoreRefusalsAreNotUncertain(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"version_conflict", store.ErrVersionConflict},
		{"vault_exists", store.ErrVaultExists},
		{"vault_conflict_sentinel", ErrConflict},
		{"vault_locked", store.ErrLocked},
		{"vault_too_large", store.ErrVaultTooLarge},
		{"corrupted_vault", store.ErrCorruptedVault},
		{"key_mode", store.ErrKeyMode},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service, st, version := populated(t)
			draft, err := service.PrepareDraft(phoneEdit())
			if err != nil {
				t.Fatal(err)
			}

			st.saveErr = tc.err
			_, err = service.CommitDraft(draft.DraftID, version, "req-1")
			if !errors.Is(err, tc.err) {
				t.Fatalf("CommitDraft error = %v, want %v", err, tc.err)
			}
			if errors.Is(err, ErrUncertain) {
				t.Fatalf("pre-write refusal %v was misclassified as ErrUncertain: %v", tc.err, err)
			}

			// After resolving the lock/conflict, committing a fresh draft with the
			// same requestID must succeed rather than failing with ErrReplay.
			st.saveErr = nil
			fresh, err := service.PrepareDraft(phoneEdit())
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := service.CommitDraft(fresh.DraftID, version, "req-1")
			if err != nil {
				t.Fatalf("follow-up CommitDraft with same requestID failed (poisoned uncertain map): %v", err)
			}
			if receipt.Version != version+1 {
				t.Fatalf("receipt version = %d, want %d", receipt.Version, version+1)
			}
		})
	}
}

// TestCommitDraftAmbiguousSaveStillMarksUncertain verifies that genuinely
// ambiguous store failures (such as ErrDirSync or arbitrary I/O errors) still
// return ErrUncertain and block requestID replay.
func TestCommitDraftAmbiguousSaveStillMarksUncertain(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"dir_sync", fmt.Errorf("%w: eio", store.ErrDirSync)},
		{"unknown_io", errors.New("disk I/O failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, st, version := populated(t)
			draft, err := service.PrepareDraft(phoneEdit())
			if err != nil {
				t.Fatal(err)
			}
			st.saveErr = tc.err
			_, err = service.CommitDraft(draft.DraftID, version, "req-ambiguous")
			if !errors.Is(err, ErrUncertain) || !errors.Is(err, tc.err) {
				t.Fatalf("ambiguous save error = %v, want ErrUncertain + %v", err, tc.err)
			}
			st.saveErr = nil
			other, err := service.PrepareDraft(phoneEdit())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.CommitDraft(other.DraftID, version, "req-ambiguous"); !errors.Is(err, ErrReplay) {
				t.Fatalf("replay after ambiguous save = %v, want ErrReplay", err)
			}
		})
	}
}

// TestCommitDraftCertaintyPartitionProperty checks across arbitrary sequences
// of definite pre-write refusals and ambiguous I/O errors that only ambiguous
// failures poison service.uncertain[requestID].
func TestCommitDraftCertaintyPartitionProperty(t *testing.T) {
	definiteErrs := []error{
		store.ErrVersionConflict,
		store.ErrVaultExists,
		ErrConflict,
		store.ErrLocked,
		store.ErrVaultTooLarge,
		store.ErrCorruptedVault,
		store.ErrKeyMode,
		store.ErrMissingKey,
		store.ErrInvalidKey,
		store.ErrPassphraseRequired,
		store.ErrUnsupportedFormat,
	}
	ambiguousErrs := []error{
		store.ErrDirSync,
		errors.New("i/o timeout"),
		errors.New("short write"),
	}

	rapid.Check(t, func(rt *rapid.T) {
		service, st, version := populated(t)
		reqID := fmt.Sprintf("req-%d", rapid.IntRange(1, 1000).Draw(rt, "req"))
		ambiguous := rapid.Bool().Draw(rt, "ambiguous")

		draft, err := service.PrepareDraft(phoneEdit())
		if err != nil {
			rt.Fatalf("PrepareDraft: %v", err)
		}
		if ambiguous {
			st.saveErr = ambiguousErrs[rapid.IntRange(0, len(ambiguousErrs)-1).Draw(rt, "ambIdx")]
		} else {
			st.saveErr = definiteErrs[rapid.IntRange(0, len(definiteErrs)-1).Draw(rt, "defIdx")]
		}

		_, err = service.CommitDraft(draft.DraftID, version, reqID)
		if err == nil {
			rt.Fatal("expected CommitDraft failure")
		}
		if errors.Is(err, ErrUncertain) != ambiguous {
			rt.Fatalf("ErrUncertain=%v for ambiguous=%v (err=%v)", errors.Is(err, ErrUncertain), ambiguous, err)
		}

		st.saveErr = nil
		nextDraft, err := service.PrepareDraft(phoneEdit())
		if err != nil {
			rt.Fatalf("second PrepareDraft: %v", err)
		}
		_, retryErr := service.CommitDraft(nextDraft.DraftID, version, reqID)
		if ambiguous {
			if !errors.Is(retryErr, ErrReplay) {
				rt.Fatalf("ambiguous failure allowed replay: %v", retryErr)
			}
		} else {
			if retryErr != nil {
				rt.Fatalf("definite pre-write refusal poisoned requestID replay: %v", retryErr)
			}
		}
	})
}
