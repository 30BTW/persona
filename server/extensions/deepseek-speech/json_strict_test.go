package deepseekspeech

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDecodeSettingsParamsSpellingAndAdditive(t *testing.T) {
	valid := `{"config":{"voice":"tide"},"secrets":{"key":"k"},"proxy":"http://proxy:8080","future":true}`
	if _, err := decodeSettingsParams(json.RawMessage(valid)); err != nil {
		t.Fatalf("additive envelope rejected: %v", err)
	}
	for _, raw := range []string{
		`{"Config":{}}`,
		`{"SECRETS":{}}`,
		`{"Proxy":"http://x"}`,
		`{"config":{},"config":{}}`,
		`{"config":{}} {}`,
		`["config"]`,
		"{\"config\":\"\xff\"}",
	} {
		if _, err := decodeSettingsParams(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted invalid envelope %s", raw)
		}
	}
}

func TestDecodeSettingsConfigKnownSpelling(t *testing.T) {
	form, err := decodeSettingsConfig(json.RawMessage(`{
		"voice":"tide",
		"chat_model":"m",
		"advanced":{"vad_silence_ms":500,"live_window_s":90,
			"chat_url":"https://api.deepseek.com","chat_headers":"{}","chat_extra":"{}"}
	}`))
	if err != nil {
		t.Fatalf("full additive config rejected: %v", err)
	}
	if form.voice() != voiceTide || form.vadSilence().Milliseconds() != 500 {
		t.Fatalf("decoded form=%+v", form)
	}

	// A null config means the schema defaults and must not fail Init/check.
	nullForm, err := decodeSettingsConfig(json.RawMessage("null"))
	if err != nil || nullForm.voice() != voiceStella {
		t.Fatalf("null config: form=%+v err=%v", nullForm, err)
	}

	for _, raw := range []string{
		`{"VOICE":"tide"}`,
		`{"Voice":"tide"}`,
		`{"advanced":{"Vad_Silence_Ms":500}}`,
		`{"advanced":{"LIVE_WINDOW_S":90}}`,
		`{"voice":"a","voice":"b"}`,
		`{"voice":"tide","advanced":{"vad_silence_ms":1,"vad_silence_ms":2}}`,
	} {
		if _, err := decodeSettingsConfig(json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted non-strict config %s", raw)
		}
	}
}

func TestValidateFrameJSON(t *testing.T) {
	if err := validateFrameJSON([]byte(`{"type":"start","mode":"live","future":1}`)); err != nil {
		t.Fatalf("canonical frame with additive key rejected: %v", err)
	}
	for _, raw := range []string{
		`{"Type":"start"}`,
		`{"type":"start","type":"end"}`,
		`{"type":"start"} trailing`,
		`[1,2]`,
		"{\"type\":\"\xff\"}",
		`{"type":"start"`,
	} {
		if err := validateFrameJSON([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid frame %s", raw)
		}
	}
}

func TestDecodeSpeakRequestExactSchema(t *testing.T) {
	req, err := decodeSpeakRequest([]byte(`{"text":"hi","voice":"tide"}`))
	if err != nil || req.Text != "hi" || req.Voice != "tide" {
		t.Fatalf("valid request=%+v err=%v", req, err)
	}
	for _, raw := range []string{
		`{"text":"hi","extra":1}`,
		`{"Text":"hi"}`,
		`{"text":"hi","text":"bye"}`,
		`null`,
		`"hi"`,
		`{"text":"hi"} {"voice":"x"}`,
	} {
		if _, err := decodeSpeakRequest([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid speak body %s", raw)
		}
	}
}

func TestSpeakRejectsMalformedStrictJSON(t *testing.T) {
	orig := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = orig })

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL + "/v1/tools/tts"

	pl := newPlugin(settingsForm{}, "sk-test-key", "en", nil)
	h := pl.Handler()

	cases := map[string]string{
		"duplicate key":     `{"text":"hi","text":"bye"}`,
		"unknown key":       `{"text":"hi","unexpected":1}`,
		"capitalized known": `{"Text":"hi"}`,
		"invalid utf8":      "{\"text\":\"hi\xff\"}",
		"trailing value":    `{"text":"hi"} {"voice":"stella"}`,
		"top-level array":   `["hi"]`,
		"top-level string":  `"hi"`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			before := hits
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/deepseek/speak",
				bytes.NewBufferString(body)))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			if hits != before {
				t.Fatalf("upstream called %d time(s) for malformed body", hits-before)
			}
		})
	}
}

func mustSettingsParams(t *testing.T, config, secret string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(wire.SettingsCheckParams{
		Config:  json.RawMessage(config),
		Secrets: map[string]string{SecretKey: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSettingsConfigEnvelopeContract(t *testing.T) {
	pl := newPlugin(settingsForm{}, "", "en", nil)

	// Full schema config (including fields this package does not consume) must
	// remain accepted: the envelope is additive.
	full := `{"voice":"tide","chat_model":"deepseek-flash",
		"advanced":{"vad_silence_ms":500,"live_window_s":90,
		"chat_url":"https://api.deepseek.com","chat_headers":"{}","chat_extra":"{}"}}`
	res, err := pl.settings(t.Context(), "check", mustSettingsParams(t, full, ""))
	if err != nil {
		t.Fatalf("additive full config rejected: %v", err)
	}
	check, ok := res.(wire.SettingsCheckResult)
	if !ok || !check.Ok {
		t.Fatalf("full config result=%+v", res)
	}

	// Known keys must use exact spelling even when the hub stays lenient.
	for _, body := range []string{
		`{"VOICE":"tide"}`,
		`{"voice":"tide","advanced":{"VAD_SILENCE_MS":500}}`,
		`{"voice":"tide","voice":"stella"}`,
		"{\"voice\":\"tide\", \"voice\": \"stella\"}",
		"{\"voice\":\"tide\xff\"}",
	} {
		_, err := pl.settings(t.Context(), "check", mustSettingsParams(t, body, ""))
		if err == nil {
			t.Fatalf("accepted non-strict config %s", body)
		}
		var pe *ext.Error
		if !errors.As(err, &pe) || pe.Code != "invalid_params" {
			t.Fatalf("config %s error=%v, want invalid_params", body, err)
		}
	}
}

func TestSettingsRejectsControlAndBidiSecret(t *testing.T) {
	orig := deepSeekTTSURL
	t.Cleanup(func() { deepSeekTTSURL = orig })
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	deepSeekTTSURL = srv.URL

	pl := newPlugin(settingsForm{}, "", "en", nil)
	for _, bad := range []string{"sk-ok\nX-Inject: 1", "sk-ok\u061c", "sk-ok with space", "sk-" + strings.Repeat("a", 513)} {
		_, err := pl.settings(t.Context(), "check", mustSettingsParams(t, `{"voice":"stella"}`, bad))
		if err == nil {
			t.Fatalf("accepted invalid secret %q", bad)
		}
		var pe *ext.Error
		if !errors.As(err, &pe) || pe.Code != "invalid_params" {
			t.Fatalf("secret %q error=%v, want invalid_params", bad, err)
		}
	}
	if hits != 0 {
		t.Fatalf("upstream called %d times for invalid secrets", hits)
	}
}

func TestStrictJSONAdditiveLargeNumbersAndLoneSurrogates(t *testing.T) {
	t.Run("additive unknown fields allow numbers outside float64 while typed fields still reject", func(t *testing.T) {
		form, err := decodeSettingsConfig(json.RawMessage(`{"voice":"tide","future_huge":1e400}`))
		if err != nil || form.voice() != voiceTide {
			t.Fatalf("decodeSettingsConfig rejected additive huge number: form=%+v err=%v", form, err)
		}
		if err := validateFrameJSON([]byte(`{"type":"start","future_huge":1e400}`)); err != nil {
			t.Fatalf("validateFrameJSON rejected additive huge number: %v", err)
		}
		if _, err := decodeSettingsConfig(json.RawMessage(`{"advanced":{"live_window_s":1e400}}`)); err == nil {
			t.Fatal("typed integer field accepted out-of-range number")
		}
	})

	t.Run("lone UTF-16 surrogate escapes are rejected while valid surrogate pairs pass", func(t *testing.T) {
		for _, bad := range []string{
			`{"text":"\ud800"}`,
			`{"text":"\udc00"}`,
			`{"text":"\ud800x"}`,
			`{"text":"x\udc00"}`,
			`{"\ud800":"v"}`,
			`{"text":"\ud800\ud800"}`,
		} {
			if err := checkStrictObject([]byte(bad), maxConfigBytes); err == nil {
				t.Fatalf("accepted lone UTF-16 surrogate: %s", bad)
			}
			if _, err := decodeSpeakRequest([]byte(bad)); err == nil {
				t.Fatalf("decodeSpeakRequest accepted lone surrogate: %s", bad)
			}
		}
		for _, good := range []string{
			`{"text":"\ud83d\ude00"}`,
			`{"text":"\\ud800"}`,
		} {
			if _, err := decodeSpeakRequest([]byte(good)); err != nil {
				t.Fatalf("valid JSON %s rejected: %v", good, err)
			}
		}
	})
}
