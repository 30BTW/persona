package main

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The hub shows an error with a code to the person, so a page that is refused while Health drains says it in their words.
func TestDrainingPagesAnswerInTheReadersLanguage(t *testing.T) {
	svc := newService(Options{})
	svc.business.Enable(true)
	if _, err := svc.business.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain}); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "ja", "zh-Hans"} {
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: lang}}
		_, rendered := svc.admitRender(svc.render)(t.Context(), req)
		_, acted := svc.admitAction(svc.action)(t.Context(), req)
		for _, err := range []error{rendered, acted} {
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != "unavailable" || coded.Message != messages[lang]["compat.error.unavailable"] {
				t.Fatalf("%s: %v", lang, err)
			}
		}
	}
}
