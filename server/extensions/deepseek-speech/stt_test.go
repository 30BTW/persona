package deepseekspeech

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestEncodeWAV(t *testing.T) {
	pcm := make([]byte, 321) // odd length to verify even truncation
	for i := 0; i < 320; i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:i+2], uint16(i))
	}
	wav := encodeWAV(pcm)
	if len(wav) != 44+320 {
		t.Fatalf("wav len=%d, want %d", len(wav), 44+320)
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[12:16]) != "fmt " || string(wav[36:40]) != "data" {
		t.Fatalf("invalid WAV header markers: %q", wav[:44])
	}
	if got := binary.LittleEndian.Uint32(wav[24:28]); got != sampleRate {
		t.Fatalf("sample rate=%d, want %d", got, sampleRate)
	}
	if got := binary.LittleEndian.Uint32(wav[40:44]); got != 320 {
		t.Fatalf("data size=%d, want 320", got)
	}
}

func TestTranscribeWAVMultipartAndResponse(t *testing.T) {
	var (
		gotAuth     string
		gotFields   map[string][]string
		gotFilename string
		gotWAVHead  []byte
	)
	const key = "sk-deepseek-test-key-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotFields = r.MultipartForm.Value
		file, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("FormFile: %v", err)
			return
		}
		defer file.Close()
		gotFilename = hdr.Filename
		data, _ := io.ReadAll(file)
		if len(data) >= 12 {
			gotWAVHead = data[:12]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id":  "req-1",
			"text":        " Hello DeepSeek. ",
			"duration_ms": 1500,
		})
	}))
	defer srv.Close()

	pcm := make([]byte, 2*bytesPerSec) // 2 seconds
	res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, key, pcm, 10.0)
	if err != nil {
		t.Fatalf("transcribeWAV: %v", err)
	}
	if gotAuth != "Bearer "+key {
		t.Fatalf("Authorization=%q, want Bearer key", gotAuth)
	}
	if len(gotFields) != 0 {
		t.Fatalf("unexpected extra multipart fields: %v", gotFields)
	}
	if gotFilename != "audio.wav" || !bytes.Equal(gotWAVHead[:4], []byte("RIFF")) || !bytes.Equal(gotWAVHead[8:12], []byte("WAVE")) {
		t.Fatalf("unexpected file upload: name=%q head=%q", gotFilename, gotWAVHead)
	}
	if len(res.sentences) != 1 {
		t.Fatalf("sentences=%+v, want 1", res.sentences)
	}
	if res.sentences[0].start != 10.0 || res.sentences[0].end != 12.0 || res.sentences[0].text != "Hello DeepSeek." {
		t.Fatalf("sentence[0] = %+v", res.sentences[0])
	}
	if res.duration != 1.5 {
		t.Fatalf("duration=%v, want 1.5", res.duration)
	}
}

func TestTranscribeWAVFallbacksAndErrors(t *testing.T) {
	t.Run("empty text yields no sentences and the chunk duration", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"request_id":"r","text":"","duration_ms":0}`))
		}))
		defer srv.Close()
		res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "k", make([]byte, bytesPerSec), 5.0)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.sentences) != 0 || res.duration != 1.0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("http status errors map to failure kinds without the key", func(t *testing.T) {
		const key = "sk-secret-do-not-leak"
		for _, tc := range []struct {
			status   int
			body     string
			wantKind string
		}{
			{http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`, failForbidden},
			{http.StatusForbidden, `{"error":"forbidden"}`, failForbidden},
			{http.StatusNotFound, `{"detail":"not found"}`, failNotFound},
			{http.StatusTooManyRequests, `{"error":{"message":"rate limit"}}`, failBusy},
			{http.StatusInternalServerError, `internal error`, failFailed},
			{http.StatusServiceUnavailable, `overloaded`, failBusy},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, key, pcm, 0)
			srv.Close()
			if err == nil || kindOf(err) != tc.wantKind {
				t.Errorf("status %d: err=%v (kind=%s), want %s", tc.status, err, kindOf(err), tc.wantKind)
			}
			if err != nil && strings.Contains(err.Error(), key) {
				t.Errorf("status %d: error leaked the key: %v", tc.status, err)
			}
		}
	})

	t.Run("audio over 120 seconds is refused before the network", func(t *testing.T) {
		tooLong := make([]byte, (maxASRSeconds+1)*bytesPerSec)
		_, err := transcribeWAV(t.Context(), &http.Client{}, "http://127.0.0.1:1", "k", tooLong, 0)
		if err == nil || kindOf(err) != failFailed {
			t.Fatalf("expected failure for long audio, got %v", err)
		}
	})
}

func TestTranscribeWAVRejectsHTTP200JSONErrors(t *testing.T) {
	rejectCases := []struct {
		name     string
		body     string
		wantKind string
	}{
		{
			name:     "nested json auth error",
			body:     `{"error":{"message":"Invalid API key"}}`,
			wantKind: failForbidden,
		},
		{
			name:     "plain string json rate limit error",
			body:     `{"error":"rate limit exceeded"}`,
			wantKind: failBusy,
		},
		{
			name:     "detail error without text field",
			body:     `{"detail":"upstream error"}`,
			wantKind: failFailed,
		},
		{
			name:     "gateway message auth error without text field",
			body:     `{"code":401,"message":"Unauthorized"}`,
			wantKind: failForbidden,
		},
		{
			name:     "json null body",
			body:     `null`,
			wantKind: failFailed,
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", pcm, 0)
			if err == nil || kindOf(err) != tc.wantKind {
				t.Fatalf("transcribeWAV got err=%v (kind=%s), want kind %s", err, kindOf(err), tc.wantKind)
			}
		})
	}

	t.Run("valid empty silence and null error field still succeed", func(t *testing.T) {
		for _, body := range []string{`{"request_id":"r","text":"","duration_ms":0}`, `{"text":"Hello","error":null}`, `{"text":"","error":false}`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", pcm, 0)
			srv.Close()
			if err != nil {
				t.Errorf("valid body %s failed unexpectedly: %v", body, err)
			}
		}
	})
}

func TestTranscribeWAVClassifiesHTTP200ErrorByBodyCode(t *testing.T) {
	cases := []struct {
		name          string
		body          string
		wantKind      string
		wantStatus    int
		wantTransient bool
	}{
		{
			name:          "gateway 429 code without rate limit substring",
			body:          `{"code":429,"message":"Too many requests"}`,
			wantKind:      failBusy,
			wantStatus:    http.StatusTooManyRequests,
			wantTransient: true,
		},
		{
			name:          "gateway 500 code classifies as transient 5xx",
			body:          `{"code":500,"message":"Internal server error"}`,
			wantKind:      failFailed,
			wantStatus:    http.StatusInternalServerError,
			wantTransient: true,
		},
		{
			name:          "nested error 503 code classifies as busy and transient",
			body:          `{"error":{"code":503,"message":"Backend unavailable"}}`,
			wantKind:      failBusy,
			wantStatus:    http.StatusServiceUnavailable,
			wantTransient: true,
		},
		{
			name:          "gateway 401 code without auth keywords classifies as forbidden",
			body:          `{"code":401,"message":"Bad credentials"}`,
			wantKind:      failForbidden,
			wantStatus:    http.StatusUnauthorized,
			wantTransient: false,
		},
		{
			name:          "gateway 404 code classifies as not found",
			body:          `{"code":404,"message":"Route missing"}`,
			wantKind:      failNotFound,
			wantStatus:    http.StatusNotFound,
			wantTransient: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", make([]byte, bytesPerSec/2), 0)
			if err == nil {
				t.Fatalf("transcribeWAV succeeded, want error with status %d", tc.wantStatus)
			}
			if gotKind := kindOf(err); gotKind != tc.wantKind {
				t.Errorf("kindOf(err) = %q, want %q (err=%v)", gotKind, tc.wantKind, err)
			}
			if gotStatus := statusOf(err); gotStatus != tc.wantStatus {
				t.Errorf("statusOf(err) = %d, want %d (err=%v)", gotStatus, tc.wantStatus, err)
			}
			if gotTransient := isTransient(err); gotTransient != tc.wantTransient {
				t.Errorf("isTransient(err) = %v, want %v (err=%v)", gotTransient, tc.wantTransient, err)
			}
		})
	}

	t.Run("transcribeWithRetries retries HTTP 200 body code 429 and succeeds", func(t *testing.T) {
		origDelays := retryDelays
		retryDelays = []time.Duration{0, 0, 0}
		t.Cleanup(func() { retryDelays = origDelays })

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if attempts.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"code":429,"message":"Too many requests"}`))
				return
			}
			_, _ = w.Write([]byte(`{"request_id":"req-2","text":"Recovered text","duration_ms":500}`))
		}))
		defer srv.Close()

		job := &transcriptionJob{
			pl:       &Plugin{client: srv.Client(), key: "sk-test"},
			ctx:      t.Context(),
			endpoint: srv.URL,
		}
		res, _, err := job.transcribeWithRetries(make([]byte, bytesPerSec/2), 0, false)
		if err != nil {
			t.Fatalf("transcribeWithRetries failed after HTTP 200 code 429: %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if len(res.sentences) != 1 || res.sentences[0].text != "Recovered text" {
			t.Fatalf("sentences = %+v, want [Recovered text]", res.sentences)
		}
	})
}

func TestTranscribeEmptyResponseFailsClosed(t *testing.T) {
	for _, body := range []string{"", "   ", "\n\t", "null", " null "} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))
		_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", make([]byte, bytesPerSec/2), 0)
		srv.Close()
		if err == nil || kindOf(err) != failFailed {
			t.Fatalf("body %q: err=%v, want failFailed", body, err)
		}
	}
}

func TestParseWAVHeaderRejectsMalformedAndNonPCM(t *testing.T) {
	valid := encodeWAV([]byte{1, 2, 3, 4})
	off, rate, ok := parseWAVHeader(valid)
	if !ok || off != 44 || rate != sampleRate {
		t.Fatalf("valid WAV rejected: off=%d rate=%d ok=%v", off, rate, ok)
	}

	// data chunk before fmt chunk must be rejected.
	dataFirst := make([]byte, 44)
	copy(dataFirst[0:4], "RIFF")
	copy(dataFirst[8:12], "WAVE")
	copy(dataFirst[12:16], "data")
	if _, _, ok := parseWAVHeader(dataFirst); ok {
		t.Fatal("parseWAVHeader accepted data chunk before fmt")
	}

	// Non-PCM format (IEEE float = 3), stereo (channels = 2), 8-bit must be rejected.
	for _, tc := range []struct {
		name   string
		mutate func(b []byte)
	}{
		{"ieee float format", func(b []byte) { binary.LittleEndian.PutUint16(b[20:22], 3) }},
		{"stereo channels", func(b []byte) { binary.LittleEndian.PutUint16(b[22:24], 2) }},
		{"8-bit sample width", func(b []byte) { binary.LittleEndian.PutUint16(b[34:36], 8) }},
		{"huge junk chunk size", func(b []byte) {
			copy(b[12:16], "JUNK")
			binary.LittleEndian.PutUint32(b[16:20], 0x7fffffff)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := append([]byte(nil), valid...)
			tc.mutate(buf)
			if _, _, ok := parseWAVHeader(buf); ok {
				t.Fatalf("parseWAVHeader accepted %s", tc.name)
			}
		})
	}
}

func TestRapidParseWAVHeaderAndRecordingTimeInvariants(t *testing.T) {
	var validPCM, validExt, invalidMut, boundaryRej int
	rapid.Check(t, func(rt *rapid.T) {
		junkSize := rapid.IntRange(0, 127).Draw(rt, "junk_size")
		wavRate := rapid.SampledFrom([]int{8000, 16000, 24000, 44100, 48000}).Draw(rt, "rate")
		validBits := rapid.SampledFrom([]uint16{0, 16}).Draw(rt, "valid_bits")

		for _, extensible := range []bool{false, true} {
			var buf bytes.Buffer
			buf.WriteString("RIFF")
			buf.Write([]byte{0, 0, 0, 0})
			buf.WriteString("WAVE")

			if junkSize > 0 {
				buf.WriteString("JUNK")
				var sz [4]byte
				binary.LittleEndian.PutUint32(sz[:], uint32(junkSize))
				buf.Write(sz[:])
				buf.Write(make([]byte, junkSize))
				if junkSize%2 == 1 {
					buf.WriteByte(0)
				}
			}

			fmtPos := buf.Len()
			buf.WriteString("fmt ")
			fmtBodySize := 16
			if extensible {
				fmtBodySize = 40
			}
			var fsz [4]byte
			binary.LittleEndian.PutUint32(fsz[:], uint32(fmtBodySize))
			buf.Write(fsz[:])

			fmtBody := make([]byte, fmtBodySize)
			if extensible {
				binary.LittleEndian.PutUint16(fmtBody[0:2], wavFormatExtensible)
				binary.LittleEndian.PutUint16(fmtBody[16:18], 22)
				binary.LittleEndian.PutUint16(fmtBody[18:20], validBits)
				copy(fmtBody[24:40], ksDataFormatSubtypePCM[:])
			} else {
				binary.LittleEndian.PutUint16(fmtBody[0:2], wavFormatPCM)
			}
			binary.LittleEndian.PutUint16(fmtBody[2:4], 1)
			binary.LittleEndian.PutUint32(fmtBody[4:8], uint32(wavRate))
			binary.LittleEndian.PutUint32(fmtBody[8:12], uint32(wavRate*2))
			binary.LittleEndian.PutUint16(fmtBody[12:14], 2)
			binary.LittleEndian.PutUint16(fmtBody[14:16], 16)
			buf.Write(fmtBody)

			buf.WriteString("data")
			buf.Write([]byte{4, 0, 0, 0})
			wantOffset := buf.Len()
			buf.Write([]byte{1, 2, 3, 4})

			raw := buf.Bytes()
			binary.LittleEndian.PutUint32(raw[4:8], uint32(len(raw)-8))

			off, rate, ok := parseWAVHeader(raw)
			if !ok || off != wantOffset || rate != wavRate {
				rt.Fatalf("valid WAV rejected: extensible=%v junk=%d got=(%d,%d,%v) want=(%d,%d,true)",
					extensible, junkSize, off, rate, ok, wantOffset, wavRate)
			}
			if extensible {
				validExt++
			} else {
				validPCM++
			}

			// Mutate one required invariant and verify rejection.
			bad := append([]byte(nil), raw...)
			fmtData := fmtPos + 8
			switch rapid.IntRange(0, 3).Draw(rt, "bad_kind") {
			case 0:
				ch := rapid.SampledFrom([]uint16{0, 2, 4, 6}).Draw(rt, "bad_ch")
				binary.LittleEndian.PutUint16(bad[fmtData+2:fmtData+4], ch)
			case 1:
				bits := rapid.SampledFrom([]uint16{0, 8, 24, 32}).Draw(rt, "bad_bits")
				binary.LittleEndian.PutUint16(bad[fmtData+14:fmtData+16], bits)
			case 2:
				af := rapid.SampledFrom([]uint16{0, 2, 3, 6, 7}).Draw(rt, "bad_fmt")
				binary.LittleEndian.PutUint16(bad[fmtData:fmtData+2], af)
			case 3:
				if extensible {
					bad[fmtData+24] ^= 0xff
				} else {
					binary.LittleEndian.PutUint16(bad[fmtData:fmtData+2], wavFormatExtensible)
				}
			}
			if _, _, ok := parseWAVHeader(bad); ok {
				rt.Fatalf("mutated WAV unexpectedly accepted")
			}
			invalidMut++
		}

		// Recording time boundary invariants.
		inRange := rapid.Float64Range(-maxRecordingSeconds, maxRecordingSeconds).Draw(rt, "in_range")
		if !validRecordingTime(inRange) {
			rt.Fatalf("in-range recording time rejected: %g", inRange)
		}
		samples := secToSamples(inRange)
		if (inRange > 1 && samples <= 0) || (inRange < -1 && samples >= 0) {
			rt.Fatalf("secToSamples(%g) wrapped to %d", inRange, samples)
		}
		over := maxRecordingSeconds * rapid.Float64Range(1.01, 1e6).Draw(rt, "over_mult")
		if rapid.Bool().Draw(rt, "neg_over") {
			over = -over
		}
		if validRecordingTime(over) || validRecordingTime(math.NaN()) || validRecordingTime(math.Inf(1)) || validRecordingTime(math.Inf(-1)) {
			rt.Fatalf("out-of-range recording time accepted: %g", over)
		}
		boundaryRej++
	})
	if validPCM == 0 || validExt == 0 || invalidMut == 0 || boundaryRej == 0 {
		t.Fatalf("anti-vacuity: validPCM=%d validExt=%d invalidMut=%d boundaryRej=%d",
			validPCM, validExt, invalidMut, boundaryRej)
	}

	// Deterministic 64 KiB WAV header boundary check: data chunk past maxWAVHeaderBytes fails closed.
	big := make([]byte, maxWAVHeaderBytes+128)
	copy(big[0:4], "RIFF")
	binary.LittleEndian.PutUint32(big[4:8], uint32(len(big)-8))
	copy(big[8:12], "WAVE")
	copy(big[12:16], "JUNK")
	binary.LittleEndian.PutUint32(big[16:20], uint32(maxWAVHeaderBytes))
	if _, _, ok := parseWAVHeader(big); ok {
		t.Fatal("parseWAVHeader accepted header spanning past 64 KiB limit")
	}
}
