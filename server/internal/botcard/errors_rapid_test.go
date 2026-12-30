package botcard

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var rapidSensitiveAuditCodes = []int{
	codeSensitiveAudit,
	codeSensitiveContent,
	codeAuditRejected,
	codeMessageSensitive,
	codeCreateContentFailed,
}

func drawSensitiveAuditCode(rt *rapid.T, label string) int {
	return rapid.SampledFrom(rapidSensitiveAuditCodes).Draw(rt, label)
}

func drawTransportHost(rt *rapid.T, label string) string {
	kind := rapid.IntRange(0, 6).Draw(rt, label+"_kind")
	switch kind {
	case 0:
		return "[::1]"
	case 1:
		h1 := rapid.IntRange(1, 0xffff).Draw(rt, label+"_h1")
		return fmt.Sprintf("[2001:db8::%x]", h1)
	case 2:
		h1 := rapid.IntRange(1, 0xffff).Draw(rt, label+"_h1")
		h2 := rapid.IntRange(1, 0xffff).Draw(rt, label+"_h2")
		return fmt.Sprintf("[2001:DB8::%X:%x]", h1, h2)
	case 3:
		zone := rapid.SampledFrom([]string{"en0", "eth0", "lo0"}).Draw(rt, label+"_zone")
		return fmt.Sprintf("[fe80::1%%25%s]", zone)
	case 4:
		oct := rapid.IntRange(1, 254).Draw(rt, label+"_oct")
		return fmt.Sprintf("[::ffff:192.0.2.%d]", oct)
	case 5:
		oct := rapid.IntRange(1, 254).Draw(rt, label+"_oct")
		return fmt.Sprintf("192.0.2.%d", oct)
	default:
		sub := rapid.SampledFrom([]string{"feishu.example", "proxy.feishu.example", "open.feishu.example"}).Draw(rt, label+"_host")
		return sub
	}
}

func drawTransportURL(rt *rapid.T, label string) string {
	scheme := rapid.SampledFrom([]string{"http", "https", "ws", "wss"}).Draw(rt, label+"_scheme")
	userinfo := rapid.SampledFrom([]string{"", "user:pass@", "bot@"}).Draw(rt, label+"_userinfo")
	host := drawTransportHost(rt, label+"_host")
	portCode := drawSensitiveAuditCode(rt, label+"_port")
	portPart := ""
	if rapid.Bool().Draw(rt, label+"_with_port") {
		portPart = ":" + strconv.Itoa(portCode)
	}
	pathCode := drawSensitiveAuditCode(rt, label+"_path_code")
	path := rapid.SampledFrom([]string{
		"",
		"/callback",
		"/open-apis/im/v1/messages",
		fmt.Sprintf("/v1/%d", pathCode),
	}).Draw(rt, label+"_path")
	qCode1 := drawSensitiveAuditCode(rt, label+"_q1")
	qCode2 := drawSensitiveAuditCode(rt, label+"_q2")
	query := rapid.SampledFrom([]string{
		"",
		fmt.Sprintf("?code=%d", qCode1),
		fmt.Sprintf("?err=%d", qCode1),
		fmt.Sprintf("?code=%d&err=%d", qCode1, qCode2),
		fmt.Sprintf("?error_code=%d&status=%d", qCode1, qCode2),
		fmt.Sprintf("?audit=%d&next=ok", qCode1),
	}).Draw(rt, label+"_query")
	frag := ""
	if rapid.Bool().Draw(rt, label+"_with_frag") {
		frag = fmt.Sprintf("#code=%d", drawSensitiveAuditCode(rt, label+"_frag"))
	}
	return scheme + "://" + userinfo + host + portPart + path + query + frag
}

// TestRapidSensitiveContentTransportURLsStayTransient verifies that IPv4, IPv6, and hostname
// transport failures carrying audit-code ports, paths, queries, or fragments are never classified
// as permanent content-audit rejections.
func TestRapidSensitiveContentTransportURLsStayTransient(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rawURL := drawTransportURL(rt, "url")
		dialHost := drawTransportHost(rt, "dial_host")
		dialPort := drawSensitiveAuditCode(rt, "dial_port")
		endpoint := fmt.Sprintf("%s:%d", dialHost, dialPort)

		shape := rapid.IntRange(0, 6).Draw(rt, "shape")
		var msg string
		switch shape {
		case 0:
			msg = fmt.Sprintf(`Get %q: context deadline exceeded`, rawURL)
		case 1:
			msg = fmt.Sprintf(`Post %q: dial tcp %s: connect: connection refused`, rawURL, endpoint)
		case 2:
			msg = fmt.Sprintf(`Post %q: read tcp [::1]:54321->%s: i/o timeout`, rawURL, endpoint)
		case 3:
			msg = fmt.Sprintf(`request (%s) failed: EOF`, rawURL)
		case 4:
			msg = fmt.Sprintf(`[%s] connection reset by peer`, rawURL)
		case 5:
			msg = fmt.Sprintf(`upstream transport error: %s timed out on port %d`, rawURL, dialPort)
		default:
			msg = fmt.Sprintf(`connect to %s/callback?code=%d failed`, endpoint, drawSensitiveAuditCode(rt, "extra_code"))
		}

		err := errors.New(msg)
		if SensitiveContentRejected(err) {
			rt.Fatalf("SensitiveContentRejected(%q) = true, want false", msg)
		}
		if Refused(err) {
			rt.Fatalf("Refused(%q) = true, want false", msg)
		}
		if !Transient(err) {
			rt.Fatalf("Transient(%q) = false, want true", msg)
		}
	})
}

// TestRapidSensitiveContentOpaqueIDsNeverMatch verifies that opaque identifiers and longer
// numbers embedding audit-code digits are excluded even inside error/audit wrappers.
func TestRapidSensitiveContentOpaqueIDsNeverMatch(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		code := drawSensitiveAuditCode(rt, "code")
		suffix := rapid.StringMatching(`[a-z0-9]{1,6}`).Draw(rt, "suffix")
		prefix := rapid.StringMatching(`[a-z]{1,4}`).Draw(rt, "prefix")
		digit := rapid.IntRange(0, 9).Draw(rt, "digit")

		id := rapid.SampledFrom([]string{
			fmt.Sprintf("om_%d", code),
			fmt.Sprintf("om_%d_%s", code, suffix),
			fmt.Sprintf("om_%s%d%s", prefix, code, suffix),
			fmt.Sprintf("req-%d", code),
			fmt.Sprintf("req-%d-%s", code, suffix),
			fmt.Sprintf("%s%d", prefix, code),
			fmt.Sprintf("%d%s", code, prefix),
			fmt.Sprintf("%d%d", code, digit),
			fmt.Sprintf("%d%d", digit, code),
		}).Draw(rt, "id")

		msg := rapid.SampledFrom([]string{
			fmt.Sprintf("send failed for message %s", id),
			fmt.Sprintf("upstream error: %s rejected", id),
			fmt.Sprintf("audit failed (%s)", id),
			fmt.Sprintf("content audit: %s", id),
			fmt.Sprintf("request %s timed out", id),
			fmt.Sprintf("code=%s", id),
			fmt.Sprintf("status: %s", id),
		}).Draw(rt, "msg")

		err := errors.New(msg)
		if SensitiveContentRejected(err) {
			rt.Fatalf("SensitiveContentRejected(%q) = true, want false", msg)
		}
		if Refused(err) {
			rt.Fatalf("Refused(%q) = true, want false", msg)
		}
		if !Transient(err) {
			rt.Fatalf("Transient(%q) = false, want true", msg)
		}
	})
}

// TestRapidSensitiveContentExplicitWrappersClassifiedRefused verifies that explicit error, audit,
// code, and canonical-like Feishu/Lark wrappers around any audit code always classify as
// SensitiveContentRejected && Refused && !Transient, even when preceded by an IPv4/IPv6 URL.
func TestRapidSensitiveContentExplicitWrappersClassifiedRefused(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		code := drawSensitiveAuditCode(rt, "code")
		word1 := rapid.SampledFrom([]string{"failed", "rejected", "blocked", "check", "denied", "policy"}).Draw(rt, "w1")
		word2 := rapid.SampledFrom([]string{"failed", "rejected", "blocked", "content", "dlp"}).Draw(rt, "w2")
		tail := rapid.SampledFrom([]string{"", " rejected", ": blocked", ", skipped", "."}).Draw(rt, "tail")

		wrapper := rapid.SampledFrom([]string{
			fmt.Sprintf("upstream error: %d%s", code, tail),
			fmt.Sprintf("upstream error: (%d)%s", code, tail),
			fmt.Sprintf("err: %d%s", code, tail),
			fmt.Sprintf("error %d%s", code, tail),
			fmt.Sprintf("err %d%s", code, tail),
			fmt.Sprintf("error=%d%s", code, tail),
			fmt.Sprintf("err=%d%s", code, tail),
			fmt.Sprintf(`{"error":%d}`, code),
			fmt.Sprintf("content audit: %d%s", code, tail),
			fmt.Sprintf("audit %s: %d%s", word1, code, tail),
			fmt.Sprintf("audit %s %s: %d%s", word1, word2, code, tail),
			fmt.Sprintf("audit %s (%d)%s", word1, code, tail),
			fmt.Sprintf("audit %s %s (%d)%s", word1, word2, code, tail),
			fmt.Sprintf("error %s (%d)%s", word1, code, tail),
			fmt.Sprintf("code=%d%s", code, tail),
			fmt.Sprintf("code: %d%s", code, tail),
			fmt.Sprintf("errcode %d%s", code, tail),
			fmt.Sprintf("error_code=%d%s", code, tail),
			fmt.Sprintf(`{"code":%d,"msg":"blocked"}`, code),
			fmt.Sprintf("upstream (%d)%s", code, tail),
			fmt.Sprintf("status (%d)%s", code, tail),
			fmt.Sprintf("feishu send (%d): rejected", code),
			fmt.Sprintf("lark reply: %d: rejected", code),
		}).Draw(rt, "wrapper")

		if rapid.Bool().Draw(rt, "uppercase_wrapper") {
			wrapper = strings.ToUpper(wrapper)
		}

		msg := wrapper
		if rapid.Bool().Draw(rt, "with_leading_url") {
			rawURL := drawTransportURL(rt, "leading_url")
			msg = fmt.Sprintf(`Post %q: %s`, rawURL, wrapper)
		}

		err := errors.New(msg)
		if !SensitiveContentRejected(err) {
			rt.Fatalf("SensitiveContentRejected(%q) = false, want true", msg)
		}
		if !Refused(err) {
			rt.Fatalf("Refused(%q) = false, want true", msg)
		}
		if Transient(err) {
			rt.Fatalf("Transient(%q) = true, want false", msg)
		}
	})
}

// TestRapidSensitiveContentStructuredCodePrecedence checks that a structured non-audit APIError
// code overrides audit-code digits in Msg, while structured audit codes are always refused and
// never transient or card/post-fallback eligible.
func TestRapidSensitiveContentStructuredCodePrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		auditCode := drawSensitiveAuditCode(rt, "audit_code")
		op := rapid.SampledFrom([]string{"send", "reply", "update card"}).Draw(rt, "op")

		nonAuditCode := rapid.SampledFrom([]int{500, 502, 503, 230001, 230020, 99991663}).Draw(rt, "non_audit")
		nonAuditMsg := rapid.SampledFrom([]string{
			fmt.Sprintf("upstream error: %d rejected", auditCode),
			fmt.Sprintf("audit failed (%d)", auditCode),
			fmt.Sprintf("code=%d", auditCode),
			fmt.Sprintf("upstream port %d failed", auditCode),
		}).Draw(rt, "non_audit_msg")
		nonAuditErr := &APIError{Op: op, Code: nonAuditCode, Msg: nonAuditMsg}
		if SensitiveContentRejected(nonAuditErr) {
			rt.Fatalf("SensitiveContentRejected(%+v) = true, want false", nonAuditErr)
		}

		auditMsg := rapid.SampledFrom([]string{
			"rejected",
			"card post markdown rejected",
			"content audit refused",
		}).Draw(rt, "audit_msg")
		auditErr := &APIError{Op: op, Code: auditCode, Msg: auditMsg}
		if !SensitiveContentRejected(auditErr) {
			rt.Fatalf("SensitiveContentRejected(%+v) = false, want true", auditErr)
		}
		if !Refused(auditErr) {
			rt.Fatalf("Refused(%+v) = false, want true", auditErr)
		}
		if Transient(auditErr) {
			rt.Fatalf("Transient(%+v) = true, want false", auditErr)
		}
		if CardRejected(auditErr) {
			rt.Fatalf("CardRejected(%+v) = true, want false", auditErr)
		}
		if PostRejected(auditErr) {
			rt.Fatalf("PostRejected(%+v) = true, want false", auditErr)
		}
	})
}

var rapidNonContentCodes = []int{
	// ChatRefused / MessageGone / RateLimited / TokenGone / sensitive audit
	230002, 232009,
	230011, 230110,
	230020, 230429, 99991400, 429,
	99991661, 99991663, 99991664,
	230028, 230022, 11312, 11248, 18054,
	// Explicit non-content switch codes (including the 8 newly added codes)
	230006, 230013, 230018, 230019, 230027, 230029, 230031, 230034,
	230038, 230049, 230050, 230054, 230070, 230075, 230111, 311176,
	99991403, 99991672, 99991679, 99992361,
}

func drawDistractingMsg(rt *rapid.T, label string) string {
	parts := rapid.SliceOfN(rapid.SampledFrom([]string{
		"card",
		"post",
		"markdown",
		"invalid",
		"open_url",
		"HTTP 429",
		"HTTP 403",
		"ErrCode: 100290",
		"invalid user resource",
		"INVALID USER RESOURCE",
		"contain sensitive data",
		"EMAIL_ADDRESS",
		"do not pass the audit",
		"311176",
		"230006",
		"code=230028",
		"99992361",
		"230099",
		"message",
		"rejected",
	}), 0, 4).Draw(rt, label+"_parts")
	return strings.Join(parts, " ")
}

// TestRapidRefusedAndTransientMutuallyExclusive asserts strict mutual exclusion between
// Refused(err) and Transient(err) across arbitrary structured, wrapped, canonical-text, and
// unstructured errors paired with distracting substrings.
func TestRapidRefusedAndTransientMutuallyExclusive(t *testing.T) {
	knownCodes := append(append([]int{}, rapidNonContentCodes...),
		0, 200, 400, 403, 500, 502, 503, 504,
		200621, 200830, 230001, 230025, 230099, 99992402,
	)

	rapid.Check(t, func(rt *rapid.T) {
		op := rapid.SampledFrom([]string{"send", "reply", "update card", "patch", "forward"}).Draw(rt, "op")
		var code int
		if rapid.Bool().Draw(rt, "known_code") {
			code = rapid.SampledFrom(knownCodes).Draw(rt, "code")
		} else {
			code = rapid.IntRange(-1, 100000000).Draw(rt, "rand_code")
		}
		msg := drawDistractingMsg(rt, "msg")

		var err error
		switch rapid.IntRange(0, 3).Draw(rt, "err_shape") {
		case 0:
			err = &APIError{Op: op, Code: code, Msg: msg}
		case 1:
			err = fmt.Errorf("deliver: %w", &APIError{Op: op, Code: code, Msg: msg})
		case 2:
			err = fmt.Errorf("feishu %s: %d %s", op, code, msg)
		default:
			err = errors.New(msg)
		}

		if Refused(err) && Transient(err) {
			rt.Fatalf("Refused and Transient both true for %v (code=%d)", err, ErrorCode(err))
		}
	})
}

// TestRapidNonContentCodesNeverTriggerCardOrPostRejected verifies that none of the non-content
// Feishu API error codes ever triggers CardRejected or PostRejected, even when paired with
// distracting "card", "post", or "markdown" error messages.
func TestRapidNonContentCodesNeverTriggerCardOrPostRejected(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom(rapidNonContentCodes).Draw(rt, "code")
		op := rapid.SampledFrom([]string{"send", "reply", "update card", "patch", "forward"}).Draw(rt, "op")
		distractor := rapid.SampledFrom([]string{
			"card",
			"post",
			"markdown",
			"invalid card markdown post payload",
			"Card element rejected in Post with Markdown",
		}).Draw(rt, "distractor")
		extra := rapid.SampledFrom([]string{"", " failed", " rejected", " HTTP 429", " timeout"}).Draw(rt, "extra")
		msg := distractor + extra

		var err error
		if rapid.Bool().Draw(rt, "wrapped") {
			err = fmt.Errorf("deliver: %w", &APIError{Op: op, Code: code, Msg: msg})
		} else {
			err = &APIError{Op: op, Code: code, Msg: msg}
		}

		if CardRejected(err) {
			rt.Fatalf("CardRejected(%v) = true, want false for non-content code %d", err, code)
		}
		if PostRejected(err) {
			rt.Fatalf("PostRejected(%v) = true, want false for non-content code %d", err, code)
		}
		if Refused(err) && Transient(err) {
			rt.Fatalf("Refused and Transient both true for non-content code %d (%v)", code, err)
		}

		switch code {
		case 230018, 230034, 230070, 99992361:
			if !Refused(err) || Transient(err) {
				rt.Fatalf("code %d: Refused=%v Transient=%v, want true/false (%v)", code, Refused(err), Transient(err), err)
			}
		case 230049:
			if Refused(err) || !Transient(err) {
				rt.Fatalf("code 230049: Refused=%v Transient=%v, want false/true (%v)", Refused(err), Transient(err), err)
			}
		case 230031, 230050, 99991403:
			if Refused(err) {
				rt.Fatalf("code %d must stay out of Refused (%v)", code, err)
			}
		}
	})
}

// TestRapidInvalidUserResourceCodeGuard verifies that any error whose ErrorCode is neither 230099
// nor 99992361 never triggers InvalidUserResource, even with adversarial message text, and that
// 99992361 and qualifying 230099 errors always match.
func TestRapidInvalidUserResourceCodeGuard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		op := rapid.SampledFrom([]string{"send", "reply", "update card", "patch"}).Draw(rt, "op")
		adversarialMsg := rapid.SampledFrom([]string{
			"ErrCode: 100290",
			"ErrCode:100290",
			"invalid user resource",
			"Invalid User Resource",
			"ErrCode: 100290 invalid user resource 99992361 230099",
		}).Draw(rt, "adversarial_msg")

		// Non-230099, non-99992361 error codes must NEVER match InvalidUserResource.
		otherCode := rapid.IntRange(0, 100000000).Filter(func(c int) bool {
			return c != 230099 && c != 99992361
		}).Draw(rt, "other_code")
		if rapid.Bool().Draw(rt, "pick_known_other") {
			otherCode = rapid.SampledFrom([]int{
				0, 200, 429, 500, 503, 200621, 200830, 230001, 230018, 230025,
				230031, 230034, 230049, 230050, 230070, 99991403, 99991672,
			}).Draw(rt, "known_other_code")
		}

		for _, err := range []error{
			&APIError{Op: op, Code: otherCode, Msg: adversarialMsg},
			fmt.Errorf("deliver: %w", &APIError{Op: op, Code: otherCode, Msg: adversarialMsg}),
			fmt.Errorf("feishu %s: %d %s", op, otherCode, adversarialMsg),
			errors.New(adversarialMsg),
		} {
			if code := ErrorCode(err); code == 230099 || code == 99992361 {
				continue
			}
			if InvalidUserResource(err) {
				rt.Fatalf("InvalidUserResource(%v) = true for ErrorCode=%d, want false", err, ErrorCode(err))
			}
		}

		// 99992361 always matches InvalidUserResource regardless of message text.
		crossAppMsg := drawDistractingMsg(rt, "cross_app_msg")
		for _, err := range []error{
			&APIError{Op: op, Code: 99992361, Msg: crossAppMsg},
			fmt.Errorf("deliver: %w", &APIError{Op: op, Code: 99992361, Msg: crossAppMsg}),
			fmt.Errorf("feishu %s: 99992361 %s", op, crossAppMsg),
		} {
			if !InvalidUserResource(err) {
				rt.Fatalf("InvalidUserResource(%v) = false, want true for 99992361", err)
			}
		}

		// 230099 with qualifying marker always matches InvalidUserResource.
		ws := rapid.SampledFrom([]string{"", " ", "  ", "\t"}).Draw(rt, "ws")
		marker := rapid.SampledFrom([]string{
			"ErrCode:" + ws + "100290",
			"errcode:" + ws + "100290",
			"invalid user resource",
			"Invalid User Resource",
			"INVALID USER RESOURCE",
		}).Draw(rt, "marker")
		prefix := rapid.SampledFrom([]string{"", "Failed to create card content, ", "ext="}).Draw(rt, "prefix")
		suffix := rapid.SampledFrom([]string{"", ", ErrMsg: failed", " (user)"}).Draw(rt, "suffix")
		qualifyingMsg := prefix + marker + suffix
		for _, err := range []error{
			&APIError{Op: op, Code: 230099, Msg: qualifyingMsg},
			fmt.Errorf("deliver: %w", &APIError{Op: op, Code: 230099, Msg: qualifyingMsg}),
			fmt.Errorf("feishu %s: 230099 %s", op, qualifyingMsg),
		} {
			if !InvalidUserResource(err) {
				rt.Fatalf("InvalidUserResource(%v) = false, want true for qualifying 230099", err)
			}
		}
	})
}
