package onboardpreset

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const bodyLimit = 16 << 10

// Routes binds the catalog, preview and explicit apply handlers. The assistant
// root is not changed; its composition root can mount these when appropriate.
func Routes(bind func(string, http.HandlerFunc), store Store) {
	bind(assistantwire.RouteOnboardPresets, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		if err := available(r.Context(), store); err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, Catalog())
	})
	bind(assistantwire.RouteOnboardPresetPreview, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		request, ok := decodeRequest(w, r, store)
		if !ok {
			return
		}
		preview, err := Preview(r.Context(), store, request)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, preview)
	})
	bind(assistantwire.RouteOnboardPresetApply, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.OwnFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		request, ok := decodeRequest(w, r, store)
		if !ok {
			return
		}
		response, err := Apply(r.Context(), store, request)
		if err != nil {
			writeError(w, err)
			return
		}
		apierr.WriteJSON(w, response)
	})
	conditional, _ := store.(ConditionalStore)
	bind(assistantwire.RouteOnboardPresetConditionalProbe, conditionalRoute(conditional, func(w http.ResponseWriter, _ *http.Request) {
		apierr.WriteJSON(w, assistantwire.OnboardPresetConditionalCapability{Version: assistantwire.OnboardPresetConditionalVersion})
	}))
	bind(assistantwire.RouteOnboardPresetConditionalApply, conditionalRoute(conditional, func(w http.ResponseWriter, r *http.Request) {
		var request assistantwire.OnboardPresetConditionalRequest
		body := http.MaxBytesReader(w, r.Body, bodyLimit)
		if err := jsonv2.UnmarshalRead(body, &request, jsonv2.RejectUnknownMembers(true), conditionalValueDecoder); err != nil {
			reqbody.WriteErr(w, err, errors.New("invalid conditional onboard preset request"))
			return
		}
		response, conflicts, err := applyConditional(r.Context(), conditional, request)
		switch {
		case errors.Is(err, ErrInvalid):
			writeError(w, err)
		case err != nil:
			writeError(w, ErrUnavailable)
		case len(conflicts) > 0:
			apierr.WriteBody(w, http.StatusConflict, map[string]any{
				"code": assistantwire.OnboardPresetSettingsConflict, "error": "Settings changed", "conflicts": conflicts,
			})
		default:
			apierr.WriteJSON(w, response)
		}
	}))
}

func conditionalRoute(store ConditionalStore, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.OwnFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		// Do not let a cached probe advertise availability after a switch or
		// manager change, and do not cache user-specific responses.
		w.Header().Set("Cache-Control", "no-store")
		if store == nil || store.CheckConditional(r.Context()) != nil {
			writeError(w, ErrUnavailable)
			return
		}
		next(w, r)
	}
}

// Permit the existing wire spelling of false (omitting the boolean member),
// but not a null payload or a member belonging to a different kind.
var conditionalValueDecoder = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFunc(func(raw []byte, value *assistantwire.OnboardPresetValue) error {
	var fields struct {
		Kind    assistantwire.OnboardPresetValueKind `json:"kind"`
		Text    jsontext.Value                       `json:"text"`
		Boolean jsontext.Value                       `json:"boolean"`
	}
	if err := jsonv2.Unmarshal(raw, &fields, jsonv2.RejectUnknownMembers(true)); err != nil {
		return err
	}
	switch fields.Kind {
	case assistantwire.OnboardPresetValueUnset:
		if fields.Text == nil && fields.Boolean == nil {
			*value = assistantwire.OnboardPresetUnset()
			return nil
		}
	case assistantwire.OnboardPresetValueBoolean:
		kind := fields.Boolean.Kind()
		if fields.Text == nil && (fields.Boolean == nil || kind == jsontext.KindTrue || kind == jsontext.KindFalse) {
			*value = assistantwire.OnboardPresetBoolean(kind == jsontext.KindTrue)
			return nil
		}
	case assistantwire.OnboardPresetValueText:
		if fields.Boolean == nil && fields.Text.Kind() == jsontext.KindString {
			return jsonv2.Unmarshal(raw, value)
		}
	}
	return ErrInvalid
}))

func decodeRequest(w http.ResponseWriter, r *http.Request, store Store) (assistantwire.OnboardPresetRequest, bool) {
	if err := available(r.Context(), store); err != nil {
		writeError(w, err)
		return assistantwire.OnboardPresetRequest{}, false
	}
	var request assistantwire.OnboardPresetRequest
	if err := reqbody.Decode(w, r, &request, bodyLimit); err != nil {
		reqbody.WriteErr(w, err, errors.New("invalid onboard preset request"))
		return assistantwire.OnboardPresetRequest{}, false
	}
	return request, true
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	if errors.Is(err, ErrInvalid) {
		status = http.StatusBadRequest
	}
	apierr.Write(w, status, err)
}
