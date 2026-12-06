package proto

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOneTapQuestionRequiresOpeningVisualEvidence(t *testing.T) {
	ix := Interaction{Kind: IxQuestion, Questions: []Question{{Question: "Roll out now?",
		Options: []QuestionOption{{Label: "Roll out"}, {Label: "Wait"}}}}}
	if _, ok := ix.OneTapQuestion(); !ok {
		t.Fatal("ordinary single question is not eligible for one-tap answering")
	}
	ix.ContextView = wire.ContextViewJSON(`{"fallback":"Canary covers one region.","sections":[{"items":[{"type":"text","text":"One region"}]}]}`)
	if _, ok := ix.OneTapQuestion(); ok {
		t.Fatal("question with evidence is eligible for one-tap answering")
	}
}
