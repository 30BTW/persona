package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

// TestGatewayMergeRejectsSymlinkAndWorldReadableDir verifies that mergeGateway
// fails closed when gateway-v1 is a symlink or has group/other permissions,
// including when planted between expireGateway and mergeGateway on first sync.
func TestGatewayMergeRejectsSymlinkAndWorldReadableDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permissions and symlinks")
	}

	t.Run("symlink-direct", func(t *testing.T) {
		s, h, at := gateSetup(t)
		outside := t.TempDir()
		if err := os.Symlink(outside, s.gatewayBase()); err != nil {
			t.Fatal(err)
		}
		id := hashID("rayneo/lifelog/v1/rec-sym")
		row := line{Key: hashID(id + "/c1"), Session: id, At: at, End: at + 1, Text: "合成敏感转写", Speaker: "unknown"}
		b := gatewayBatch{
			window:      gatewayWindow{From: at - 1000, To: at + 1000},
			records:     map[string]bool{},
			clips:       map[string]bool{},
			quarantined: map[string]bool{},
			oversized:   map[string]bool{},
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ok, err := s.mergeGateway(ctx, []line{row}, b)
		if ok || err == nil || err.Code != "gateway_storage" {
			t.Fatalf("mergeGateway followed symlink: ok=%v err=%v", ok, err)
		}
		if h.putCalls != 0 {
			t.Fatalf("putSensitive called on symlinked gateway dir: %d", h.putCalls)
		}
		entries, rerr := os.ReadDir(outside)
		if rerr != nil || len(entries) != 0 {
			t.Fatalf("files written outside data dir: entries=%d err=%v", len(entries), rerr)
		}
	})

	t.Run("world-readable-dir", func(t *testing.T) {
		s, h, at := gateSetup(t)
		if err := os.MkdirAll(s.gatewayBase(), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(s.gatewayBase(), 0755); err != nil {
			t.Fatal(err)
		}
		id := hashID("rayneo/lifelog/v1/rec-perm")
		row := line{Key: hashID(id + "/c1"), Session: id, At: at, End: at + 1, Text: "合成敏感转写", Speaker: "unknown"}
		b := gatewayBatch{
			window:      gatewayWindow{From: at - 1000, To: at + 1000},
			records:     map[string]bool{},
			clips:       map[string]bool{},
			quarantined: map[string]bool{},
			oversized:   map[string]bool{},
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ok, err := s.mergeGateway(ctx, []line{row}, b)
		if ok || err == nil || err.Code != "gateway_storage" {
			t.Fatalf("mergeGateway wrote into 0755 dir: ok=%v err=%v", ok, err)
		}
		if h.putCalls != 0 {
			t.Fatalf("putSensitive called on 0755 gateway dir: %d", h.putCalls)
		}
		entries, rerr := os.ReadDir(s.gatewayBase())
		if rerr != nil || len(entries) != 0 {
			t.Fatalf("files written into 0755 dir: entries=%d err=%v", len(entries), rerr)
		}
	})

	t.Run("symlink-planted-during-first-pull", func(t *testing.T) {
		s, h, at := gateSetup(t)
		outside := t.TempDir()
		s.portal.client = func(_ context.Context, _ int, _ *string) (transport.Page, *ext.Error) {
			// expireGateway already saw ErrNotExist; plant a symlink before mergeGateway runs.
			if err := os.Symlink(outside, s.gatewayBase()); err != nil {
				t.Fatalf("plant symlink: %v", err)
			}
			return syntheticPage("", syntheticItem("rec-mid", "c1", "合成敏感转写", at)), nil
		}
		_, err := s.gatewayRun(t.Context(), nil, false, true)
		if err == nil || err.Code != "gateway_storage" {
			t.Fatalf("gatewayRun followed mid-pull symlink: err=%v", err)
		}
		if h.putCalls != 0 {
			t.Fatalf("putSensitive called on mid-pull symlink: %d", h.putCalls)
		}
		entries, rerr := os.ReadDir(outside)
		if rerr != nil || len(entries) != 0 {
			t.Fatalf("files written outside data dir: entries=%d err=%v", len(entries), rerr)
		}
	})
}

// TestGatewayConcurrentMergeAndDigestScanNoFault verifies that concurrent
// gateway commits (mergeGateway renaming .pending -> .json) and expirations
// never cause recordDigestScanAll / recordDigestObserveAndFeed to see a torn
// (.pending, .json) state and permanently fault the digest runtime.
func TestGatewayConcurrentMergeAndDigestScanNoFault(t *testing.T) {
	s, h, at := gateSetup(t)
	now := time.UnixMilli(at).UTC().Add(10 * time.Minute)
	s.digest.now = func() time.Time { return now }

	ok, msg := s.recordDigestEnable()
	if !ok {
		t.Fatalf("enable digest: %s", msg)
	}

	const rounds = 200
	var scanErr atomic.Value
	stop := make(chan struct{})
	started := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent reader exercising recordDigestScanAll, observe, display inspect, and inbox check.
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.recordDigestScanAll(); err != nil {
				scanErr.CompareAndSwap(nil, err)
				return
			}
			s.recordDigestObserveAndFeed()
			_ = s.recordDigestDisplayInputs()
			_ = s.recordDigestAppendInbox(wire.ConnectorCollectResult{}, now)
		}
	}()

	<-started
	b := gatewayBatch{
		window:      gatewayWindow{From: at - 10_000, To: at + 10_000_000},
		records:     map[string]bool{},
		clips:       map[string]bool{},
		quarantined: map[string]bool{},
		oversized:   map[string]bool{},
	}
	id := hashID("rayneo/lifelog/v1/rec-concurrent")
	mergeCtx, mergeCancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer mergeCancel()
	for i := 0; i < rounds; i++ {
		row := line{
			Key:     hashID(fmt.Sprintf("%s/clip-%d", id, i%4)),
			Session: id,
			At:      at + int64(i+1)*10,
			End:     at + int64(i+1)*10 + 5,
			Text:    fmt.Sprintf("并发写入测试片段第 %d 轮", i),
			Speaker: "unknown",
		}
		if _, err := s.mergeGateway(mergeCtx, []line{row}, b); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("round %d mergeGateway failed: %v", i, err)
		}
		if i%25 == 24 {
			// Also exercise expireGateway concurrently with readers.
			if err := s.expireGateway(time.UnixMilli(at).UTC().Add(40 * 24 * time.Hour)); err != nil {
				close(stop)
				wg.Wait()
				t.Fatalf("round %d expireGateway failed: %v", i, err)
			}
		}
		if err, _ := scanErr.Load().(error); err != nil {
			break
		}
	}
	close(stop)
	wg.Wait()

	if err, _ := scanErr.Load().(error); err != nil {
		t.Fatalf("concurrent recordDigestScanAll failed during gateway mutation: %v", err)
	}
	s.digest.Lock()
	faulted := s.digest.fault
	faultMsg := s.digest.faultMessage
	enabled := s.digest.enabled.Load()
	s.digest.Unlock()
	if faulted || !enabled {
		t.Fatalf("digest runtime permanently faulted during concurrent sync: fault=%v enabled=%v msg=%q", faulted, enabled, faultMsg)
	}
	if h.putCalls == 0 {
		t.Fatal("expected committed KB writes")
	}
}

// TestPreviewExcludesZeroDurationTomorrowMidnight checks that previewToday
// treats dayEnd as exclusive [dayStart, dayEnd), so a zero-duration clip at
// tomorrow's exact local midnight never leaks into today's preview.
func TestPreviewExcludesZeroDurationTomorrowMidnight(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	dayEnd := time.Date(2026, 12, 16, 0, 0, 0, 0, loc)
	s, _ := previewTestSetup(t, now, dayStart)
	req := previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI)

	tomorrowMidnight := previewTestItem("rec-midnight", "c0", "明天零点零时长片段。", dayEnd.UnixMilli(), dayEnd.UnixMilli())
	installPreviewPages(t, s, previewWindowPage(dayStart.Add(-time.Hour), dayEnd.Add(time.Hour), "", tomorrowMidnight))

	v, code := s.previewToday(t.Context(), req, now)
	if code != previewEmpty {
		t.Fatalf("tomorrow midnight clip leaked into today preview: code=%s text=%q", code, viewText(v))
	}
	if strings.Contains(viewText(v), "明天零点零时长片段") {
		t.Fatal("tomorrow midnight clip text rendered in today preview")
	}

	// Paired with a valid clip ending just before midnight, only today's clip appears.
	todayClip := previewTestItem("rec-today", "c1", "今天正常片段。", dayEnd.Add(-time.Second).UnixMilli(), dayEnd.Add(-time.Millisecond).UnixMilli())
	installPreviewPages(t, s, previewWindowPage(dayStart.Add(-time.Hour), dayEnd.Add(time.Hour), "", todayClip, tomorrowMidnight))
	v, code = s.previewToday(t.Context(), req, now)
	if code != previewOK || !strings.Contains(viewText(v), "今天正常片段") || strings.Contains(viewText(v), "明天零点零时长片段") {
		t.Fatalf("unexpected mixed boundary preview: code=%s text=%q", code, viewText(v))
	}
}

// TestGatewayConfinementAndPreviewBoundsProperty exercises directory confinement
// and preview [dayStart, dayEnd) boundary invariants across random rapid seeds.
func TestGatewayConfinementAndPreviewBoundsProperty(t *testing.T) {
	var (
		safeCommittedCount int
		unsafeBlockedCount int
		previewInCount     int
		previewOutCount    int
	)

	rapid.Check(t, func(rt *rapid.T) {
		loc := time.FixedZone("UTC+8", 8*3600)
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
		dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
		dayEnd := time.Date(2026, 12, 16, 0, 0, 0, 0, loc)

		// Part 1: Preview boundary [dayStart, dayEnd) including exact dayEnd zero-duration clips.
		offsetMS := rapid.Int64Range(-5_000, int64(24*time.Hour/time.Millisecond)+5_000).Draw(rt, "offsetMS")
		durMS := rapid.Int64Range(0, 5_000).Draw(rt, "durMS")
		// Explicitly sample exact dayEnd zero-duration boundary with non-trivial probability.
		if rapid.IntRange(0, 5).Draw(rt, "forceExactBoundary") == 0 {
			offsetMS = int64(24 * time.Hour / time.Millisecond)
			durMS = 0
		}
		clipStart := dayStart.UnixMilli() + offsetMS
		clipEnd := clipStart + durMS

		sPrev, _ := previewTestSetup(t, now, dayStart)
		item := previewTestItem("prop-rec", "prop-clip", "属性边界测试片段。", clipStart, clipEnd)
		sPrev.portal.raw = func(context.Context, int, *string) (transport.Page, error) {
			return previewWindowPage(dayStart.Add(-time.Hour), dayEnd.Add(time.Hour), "", item), nil
		}
		v, code := sPrev.previewToday(t.Context(), previewReq("gateway_preview", previewOwnerID, "Asia/Shanghai", previewMinUI), now)
		wantIncluded := clipStart >= dayStart.UnixMilli() && clipStart < dayEnd.UnixMilli() && clipEnd <= dayEnd.UnixMilli()
		if wantIncluded {
			previewInCount++
			if code != previewOK || !strings.Contains(viewText(v), "属性边界测试片段") {
				rt.Fatalf("clip [%d,%d] expected included in [%d,%d), got code=%s", clipStart, clipEnd, dayStart.UnixMilli(), dayEnd.UnixMilli(), code)
			}
		} else {
			previewOutCount++
			if code != previewEmpty || strings.Contains(viewText(v), "属性边界测试片段") {
				rt.Fatalf("clip [%d,%d] expected excluded from [%d,%d), got code=%s", clipStart, clipEnd, dayStart.UnixMilli(), dayEnd.UnixMilli(), code)
			}
		}

		// Part 2: Gateway directory confinement (safe private vs symlink/non-private).
		if runtime.GOOS != "windows" {
			mode := rapid.SampledFrom([]string{"safe", "symlink", "perm0755"}).Draw(rt, "dirMode")
			s, h, at := gateSetup(t)
			var outside string
			switch mode {
			case "symlink":
				outside = t.TempDir()
				if err := os.Symlink(outside, s.gatewayBase()); err != nil {
					rt.Fatal(err)
				}
			case "perm0755":
				if err := os.MkdirAll(s.gatewayBase(), 0700); err != nil {
					rt.Fatal(err)
				}
				if err := os.Chmod(s.gatewayBase(), 0755); err != nil {
					rt.Fatal(err)
				}
			}
			id := hashID("rayneo/lifelog/v1/prop-dir")
			row := line{Key: hashID(id + "/c1"), Session: id, At: at, End: at + 1, Text: "目录隔离测试", Speaker: "unknown"}
			b := gatewayBatch{
				window:      gatewayWindow{From: at - 1000, To: at + 1000},
				records:     map[string]bool{},
				clips:       map[string]bool{},
				quarantined: map[string]bool{},
				oversized:   map[string]bool{},
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			committed, err := s.mergeGateway(ctx, []line{row}, b)
			cancel()
			if mode == "safe" {
				safeCommittedCount++
				if !committed || err != nil || h.putCalls != 1 {
					rt.Fatalf("safe merge failed: committed=%v err=%v puts=%d", committed, err, h.putCalls)
				}
			} else {
				unsafeBlockedCount++
				if committed || err == nil || err.Code != "gateway_storage" || h.putCalls != 0 {
					rt.Fatalf("unsafe mode %s was not blocked: committed=%v err=%v puts=%d", mode, committed, err, h.putCalls)
				}
				if outside != "" {
					if entries, rerr := os.ReadDir(outside); rerr != nil || len(entries) != 0 {
						rt.Fatalf("symlink target polluted: entries=%d err=%v", len(entries), rerr)
					}
				}
			}
		}
	})

	if previewInCount == 0 || previewOutCount == 0 {
		t.Fatalf("preview anti-vacuity failed: in=%d out=%d", previewInCount, previewOutCount)
	}
	if runtime.GOOS != "windows" && (safeCommittedCount == 0 || unsafeBlockedCount == 0) {
		t.Fatalf("confinement anti-vacuity failed: safe=%d unsafe=%d", safeCommittedCount, unsafeBlockedCount)
	}
}

func TestReadPrivateLimitBoundsAndRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte(`{"Failures":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	var st gatewayStatus
	if !readPrivateLimit(good, &st, 64) || st.Failures != 2 {
		t.Fatalf("readPrivateLimit rejected valid file: st=%+v", st)
	}
	var tiny gatewayStatus
	if readPrivateLimit(good, &tiny, 4) {
		t.Fatal("readPrivateLimit accepted file exceeding limit")
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link.json")
		if err := os.Symlink(good, link); err != nil {
			t.Fatal(err)
		}
		var sym gatewayStatus
		if readPrivateLimit(link, &sym, 64) {
			t.Fatal("readPrivateLimit followed symlink")
		}
	}
}
