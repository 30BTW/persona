package outwardpreview

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
)

type fakeInvoker struct {
	method string
	in     any
	out    any
	err    error
}

func (f *fakeInvoker) Invoke(_ context.Context, method string, in, out any) error {
	f.method, f.in, f.out = method, in, out
	if f.err != nil {
		return f.err
	}
	raw, _ := json.Marshal(map[string]any{
		"summary": "Send mail to friend@example.com",
		"preview": map[string]any{"channel": "mail_send", "operation": "send", "body": "Hello"},
	})
	return json.Unmarshal(raw, out)
}

func TestDescribeApprovalGenericSeam(t *testing.T) {
	inv := &fakeInvoker{}
	act := connector.Action{Name: "mail_send"}
	gotAct, summary, err := DescribeApproval(context.Background(), inv, act, "mail", "mail_send", json.RawMessage(`{"text":"Hello"}`))
	if err != nil || summary != "Send mail to friend@example.com" || gotAct.Preview == nil || gotAct.Preview.Channel != "mail_send" || gotAct.Preview.Body != "Hello" {
		t.Fatalf("DescribeApproval = %+v %q %v", gotAct, summary, err)
	}
	if inv.method != "actions.describe" {
		t.Fatalf("method = %q", inv.method)
	}
	if _, _, err := DescribeApproval(context.Background(), struct{}{}, act, "mail", "mail_send", nil); err == nil {
		t.Fatal("unsupported client must fail")
	}
	failing := &fakeInvoker{err: errors.New("boom")}
	if _, _, err := DescribeApproval(context.Background(), failing, act, "mail", "mail_send", nil); err == nil {
		t.Fatal("invoke error must propagate")
	}
	fallback := &fakeSummarizer{summary: "fallback summary"}
	gotAct, summary, err = DescribeApproval(context.Background(), fallback, act, "mail", "mail_send", json.RawMessage(`{}`))
	if err != nil || summary != "fallback summary" || gotAct.Preview != nil {
		t.Fatalf("fallback = %+v %q %v", gotAct, summary, err)
	}
}

type fakeSummarizer struct{ summary string }

func (f *fakeSummarizer) SendSummary(json.RawMessage) (string, error) { return f.summary, nil }
