package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/httpapi"
	"pulse-mesh/cloud/internal/ingest"
)

func TestDiagnosisRejectsInvalidAIFeaturesBeforeSideEffects(t *testing.T) {
	for _, feature := range []string{"dominant_hz", "peak_amplitude", "low_band", "mid_band", "high_band"} {
		for _, invalid := range []struct {
			name  string
			value any
		}{
			{"missing", nil},
			{"null", nil},
			{"boolean", false},
			{"string", "0"},
		} {
			t.Run(feature+"/"+invalid.name, func(t *testing.T) {
				payload := map[string]any{
					"device_id": "motor-01", "event_id": "invalid-ai", "fault": "bearing_wear",
					"dominant_hz": 120.0, "peak_amplitude": 0.6,
					"low_band": 0.0, "mid_band": 0.1, "high_band": 0.9,
				}
				if invalid.name == "missing" {
					delete(payload, feature)
				} else {
					payload[feature] = invalid.value
				}
				var aiCalls atomic.Int32
				ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					aiCalls.Add(1)
					writeJSON(writer, payload)
				}))
				defer ai.Close()
				store := diagnose.NewStore(10)
				engine := alerts.New(time.Minute)
				client := diagnose.NewClientWithBreaker(ai.URL, time.Second, 1, time.Minute)
				handler := httpapi.New(ingest.NewStore(), engine, client, store)
				body, err := json.Marshal(diagnose.Request{
					DeviceID: "motor-01", EventID: "invalid-ai", Values: make([]float64, 1024),
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
					if response.Code != status {
						t.Errorf("invalid AI feature: status=%d body=%s, want %d", response.Code, response.Body.String(), status)
					}
					var result map[string]any
					if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
						t.Fatal(err)
					}
					if result["error"] == nil {
						t.Error("missing JSON upstream error")
					}
				}
				if aiCalls.Load() != 1 || store.Count() != 0 || len(engine.List("", true)) != 0 {
					t.Errorf("invalid AI response side effects: AI=%d diagnoses=%d alerts=%d", aiCalls.Load(), store.Count(), len(engine.List("", true)))
				}
			})
		}
	}
}

func TestDiagnosisRejectsOutOfRangeAIBandsBeforeSideEffects(t *testing.T) {
	for _, band := range []string{"low_band", "mid_band", "high_band"} {
		t.Run(band, func(t *testing.T) {
			payload := map[string]any{
				"device_id": "motor-01", "event_id": "invalid-band", "fault": "bearing_wear",
				"dominant_hz": 120.0, "peak_amplitude": 0.6,
				"low_band": 0.0, "mid_band": 0.0, "high_band": 0.0,
			}
			payload[band] = 1.04
			var aiCalls atomic.Int32
			ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				aiCalls.Add(1)
				writeJSON(writer, payload)
			}))
			defer ai.Close()
			store := diagnose.NewStore(10)
			engine := alerts.New(time.Minute)
			client := diagnose.NewClientWithBreaker(ai.URL, time.Second, 1, time.Minute)
			handler := httpapi.New(ingest.NewStore(), engine, client, store)
			body, err := json.Marshal(diagnose.Request{
				DeviceID: "motor-01", EventID: "invalid-band", Values: make([]float64, 1024),
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
				if response.Code != status {
					t.Errorf("invalid AI band: status=%d body=%s, want %d", response.Code, response.Body.String(), status)
				}
				var result map[string]any
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result["error"] == nil {
					t.Error("missing JSON upstream error")
				}
			}
			if aiCalls.Load() != 1 || store.Count() != 0 || len(engine.List("", true)) != 0 {
				t.Errorf("invalid AI band caused side effects: AI=%d diagnoses=%d alerts=%d", aiCalls.Load(), store.Count(), len(engine.List("", true)))
			}
		})
	}
}

func TestDiagnosisRejectsImpossibleAIFrequencyBeforeSideEffects(t *testing.T) {
	for _, rate := range []float64{0, 240.011, 1000, 1e308} {
		t.Run(fmt.Sprintf("rate=%g", rate), func(t *testing.T) {
			var calls atomic.Int32
			ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				calls.Add(1)
				var input diagnose.Request
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
					t.Error(err)
					return
				}
				writeJSON(writer, diagnose.Result{
					DeviceID: input.DeviceID, EventID: input.EventID, DominantHz: input.SampleRateHz,
					PeakAmplitude: 0.6, HighBand: 1, Fault: "bearing_wear",
				})
			}))
			defer ai.Close()
			store := diagnose.NewStore(10)
			engine := alerts.New(time.Minute)
			client := diagnose.NewClientWithBreaker(ai.URL, time.Second, 1, time.Minute)
			handler := httpapi.New(ingest.NewStore(), engine, client, store)
			body, err := json.Marshal(diagnose.Request{
				DeviceID: "motor-01", EventID: "impossible-frequency", SampleRateHz: rate, Values: make([]float64, 1024),
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
				if response.Code != status {
					t.Errorf("impossible frequency: status=%d body=%s, want %d", response.Code, response.Body.String(), status)
				}
				var result map[string]string
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result["error"] == "" {
					t.Errorf("missing upstream JSON error: %s (%v)", response.Body.String(), err)
				}
			}
			if calls.Load() != 1 || store.Count() != 0 || len(engine.List("", true)) != 0 {
				t.Errorf("impossible frequency caused side effects: AI=%d diagnoses=%d alerts=%d", calls.Load(), store.Count(), len(engine.List("", true)))
			}
		})
	}
}

func TestDiagnosisRejectsInvalidAIUTF8BeforeSideEffects(t *testing.T) {
	for _, field := range []string{"device_id", "event_id", "unused"} {
		for _, invalid := range []string{"\xff", "\xe7", "\xc0\xaf", "\xed\xa0\x80"} {
			t.Run(fmt.Sprintf("%s/%x", field, invalid), func(t *testing.T) {
				identity := "motor-" + strings.Repeat("\ufffd", len(invalid))
				payload := map[string]any{
					"device_id": identity, "event_id": identity, "fault": "bearing_wear",
					"dominant_hz": 120, "peak_amplitude": 0.6,
					"low_band": 0, "mid_band": 0.1, "high_band": 0.9,
				}
				payload[field] = "invalid-marker"
				encoded, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				wire := strings.Replace(string(encoded), "invalid-marker", "motor-"+invalid, 1)
				var aiCalls atomic.Int32
				ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					aiCalls.Add(1)
					writer.Header().Set("Content-Type", "application/json")
					_, _ = writer.Write([]byte(wire))
				}))
				defer ai.Close()
				store := diagnose.NewStore(10)
				engine := alerts.New(time.Minute)
				client := diagnose.NewClientWithBreaker(ai.URL, time.Second, 1, time.Minute)
				handler := httpapi.New(ingest.NewStore(), engine, client, store)
				body, err := json.Marshal(diagnose.Request{
					DeviceID: identity, EventID: identity, Values: make([]float64, 1024),
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
					if response.Code != status {
						t.Errorf("invalid AI encoding: status=%d body=%s, want %d", response.Code, response.Body.String(), status)
					}
					var result map[string]any
					if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result["error"] == nil {
						t.Errorf("missing JSON upstream error: %s (%v)", response.Body.String(), err)
					}
				}
				if aiCalls.Load() != 1 || store.Count() != 0 || len(engine.List("", true)) != 0 {
					t.Errorf("invalid AI encoding caused side effects: AI=%d diagnoses=%d alerts=%d", aiCalls.Load(), store.Count(), len(engine.List("", true)))
				}
			})
		}
	}
}

func TestDiagnosisRejectsUnpairedAIUnicodeEscapesBeforeSideEffects(t *testing.T) {
	for _, field := range []string{"device_id", "event_id", "unused", "key"} {
		for _, escaped := range []string{`\ud800`, `\udc00`} {
			t.Run(field+"/"+escaped, func(t *testing.T) {
				const identity = "motor-\ufffd"
				payload := map[string]any{
					"device_id": identity, "event_id": identity, "fault": "bearing_wear",
					"dominant_hz": 120, "peak_amplitude": 0.6,
					"low_band": 0, "mid_band": 0.1, "high_band": 0.9,
				}
				if field == "key" {
					payload["invalid-marker"] = "ignored"
				} else {
					payload[field] = "invalid-marker"
				}
				encoded, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				wire := strings.Replace(string(encoded), "invalid-marker", "motor-"+escaped, 1)
				var calls atomic.Int32
				ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, wire)
				}))
				defer ai.Close()
				directory := t.TempDir()
				store, err := diagnose.OpenStore(filepath.Join(directory, "diagnoses.jsonl"), 10)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				engine, err := alerts.OpenStore(filepath.Join(directory, "alerts.jsonl"), time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				defer engine.Close()
				client := diagnose.NewClientWithBreaker(ai.URL, time.Second, 1, time.Minute)
				handler := httpapi.New(ingest.NewStore(), engine, client, store)
				body, err := json.Marshal(diagnose.Request{
					DeviceID: identity, EventID: identity, Values: make([]float64, 1024),
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, want := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
					var result map[string]string
					if response.Code != want || json.Unmarshal(response.Body.Bytes(), &result) != nil || result["error"] == "" {
						t.Errorf("unpaired AI escape: status=%d body=%s, want %d", response.Code, response.Body.String(), want)
					}
					if want == http.StatusBadGateway && !strings.Contains(result["error"], "surrogate") {
						t.Errorf("unpaired escape did not produce an encoding error: %v", result)
					}
				}
				if calls.Load() != 1 || store.Count() != 0 || len(engine.List("", true)) != 0 {
					t.Errorf("unpaired AI escape caused side effects: AI=%d diagnoses=%d alerts=%d", calls.Load(), store.Count(), len(engine.List("", true)))
				}
				for _, name := range []string{"diagnoses", "alerts"} {
					content, err := os.ReadFile(filepath.Join(directory, name+".jsonl"))
					if err != nil || len(content) != 0 {
						t.Errorf("invalid response changed %s journal: bytes=%d err=%v", name, len(content), err)
					}
				}
			})
		}
	}
}

func TestDiagnosisRejectsTruncatedHTTPBodyContainingCompleteJSON(t *testing.T) {
	for _, framing := range []string{"content-length", "chunked"} {
		for _, complete := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/complete=%v", framing, complete), func(t *testing.T) {
				payload, err := json.Marshal(diagnose.Result{
					DeviceID: "motor-01", EventID: "framing-event", Fault: "bearing_wear",
					DominantHz: 120, PeakAmplitude: 0.6, HighBand: 1,
				})
				if err != nil {
					t.Fatal(err)
				}
				var calls atomic.Int32
				ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					calls.Add(1)
					if _, err := io.Copy(io.Discard, request.Body); err != nil {
						t.Error(err)
						return
					}
					connection, buffer, err := writer.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer connection.Close()
					wire := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n"
					if framing == "content-length" {
						length := len(payload)
						if !complete {
							length++
						}
						wire += "Content-Length: " + strconv.Itoa(length) + "\r\n\r\n" + string(payload)
					} else {
						wire += fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(payload), payload)
						if complete {
							wire += "0\r\n\r\n"
						}
					}
					if _, err := buffer.WriteString(wire); err != nil {
						t.Error(err)
						return
					}
					if err := buffer.Flush(); err != nil {
						t.Error(err)
					}
				}))
				defer ai.Close()
				store := diagnose.NewStore(10)
				engine := alerts.New(time.Hour)
				client := diagnose.NewClientWithBreaker(ai.URL, time.Second, 1, time.Minute)
				handler := httpapi.New(ingest.NewStore(), engine, client, store)
				body, err := json.Marshal(diagnose.Request{DeviceID: "motor-01", EventID: "framing-event", Values: make([]float64, 1024)})
				if err != nil {
					t.Fatal(err)
				}
				for attempt, want := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
					if complete {
						want = http.StatusOK
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
					if response.Code != want {
						t.Fatalf("attempt %d: status=%d body=%s, want %d", attempt, response.Code, response.Body.String(), want)
					}
					if !complete {
						var result map[string]string
						if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result["error"] == "" {
							t.Fatalf("missing JSON error: %s (%v)", response.Body.String(), err)
						}
						if attempt == 0 && !strings.Contains(result["error"], "read ai response") {
							t.Fatalf("truncation was not rejected during body reading: %v", result)
						}
					}
				}
				wantCount := 0
				if complete {
					wantCount = 1
				}
				if calls.Load() != 1 || store.Count() != wantCount || len(engine.List("", true)) != wantCount {
					t.Fatalf("AI=%d diagnoses=%d alerts=%d, want 1/%d/%d", calls.Load(), store.Count(), len(engine.List("", true)), wantCount, wantCount)
				}
			})
		}
	}
}
