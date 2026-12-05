package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/httpapi"
	"pulse-mesh/cloud/internal/ingest"
)

func TestJSONRequestsRejectInvalidUTF8BeforeSideEffects(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/samples", "/api/v1/samples/batch", "/api/v1/diagnose"} {
		for _, field := range []string{"device_id", "event_id", "unused"} {
			for _, invalid := range []string{"\xff", "\xe7", "\xc0\xaf", "\xed\xa0\x80"} {
				t.Run(fmt.Sprintf("%s/%s/%x", endpoint, field, invalid), func(t *testing.T) {
					payload := map[string]any{
						"device_id": "motor-01", "event_id": "event-01", "metric": "vibration",
						"value": 4.8, "level": "critical", "values": make([]float64, 1024),
					}
					payload[field] = "invalid-marker"
					encoded, err := json.Marshal(payload)
					if err != nil {
						t.Fatal(err)
					}
					body := strings.Replace(string(encoded), "invalid-marker", invalid, 1)
					if endpoint == "/api/v1/samples/batch" {
						body = `[{"device_id":"valid","metric":"vibration","value":4.8,"level":"critical"},` + body + `]`
					}
					var aiCalls atomic.Int32
					ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
						aiCalls.Add(1)
						var input diagnose.Request
						if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
							t.Error(err)
							return
						}
						writeJSON(writer, diagnose.Result{DeviceID: input.DeviceID, EventID: input.EventID, Fault: "bearing_wear"})
					}))
					defer ai.Close()
					samples := ingest.NewStore()
					diagnoses := diagnose.NewStore(10)
					engine := alerts.New(time.Minute)
					handler := httpapi.New(samples, engine, diagnose.NewClient(ai.URL), diagnoses)
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body)))
					if response.Code != http.StatusBadRequest {
						t.Errorf("invalid UTF-8 returned %d, want 400", response.Code)
					}
					var result map[string]any
					if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result["error"] == nil {
						t.Errorf("missing JSON error: %s (%v)", response.Body.String(), err)
					}
					if samples.Count() != 0 || diagnoses.Count() != 0 || len(engine.List("", true)) != 0 || aiCalls.Load() != 0 {
						t.Errorf("invalid UTF-8 caused writes or analysis: samples=%d diagnoses=%d alerts=%d AI=%d", samples.Count(), diagnoses.Count(), len(engine.List("", true)), aiCalls.Load())
					}
				})
			}
		}
	}
}

func TestJSONRequestsPreserveUnicodeAndBodyLimit(t *testing.T) {
	const device = "电机-\ufffd-😀"
	const limit = 128 * 1024
	for _, endpoint := range []string{"/api/v1/samples", "/api/v1/samples/batch", "/api/v1/diagnose"} {
		for _, size := range []int{0, limit, limit + 1} {
			t.Run(fmt.Sprintf("%s/size=%d", endpoint, size), func(t *testing.T) {
				body, err := json.Marshal(map[string]any{
					"device_id": device, "metric": "vibration", "value": 0, "values": make([]float64, 1024),
				})
				if err != nil {
					t.Fatal(err)
				}
				if endpoint == "/api/v1/samples/batch" {
					body = append(append([]byte{'['}, body...), ']')
				}
				if size > 0 {
					body = append(body, bytes.Repeat([]byte{' '}, size-len(body))...)
				}
				var aiCalls atomic.Int32
				ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					aiCalls.Add(1)
					var input diagnose.Request
					if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
						t.Error(err)
						return
					}
					if input.DeviceID != device {
						t.Errorf("forwarded Unicode identity changed: %q", input.DeviceID)
					}
					writeJSON(writer, diagnose.Result{DeviceID: input.DeviceID, Fault: "normal"})
				}))
				defer ai.Close()
				samples := ingest.NewStore()
				diagnoses := diagnose.NewStore(10)
				engine := alerts.New(time.Minute)
				handler := httpapi.New(samples, engine, diagnose.NewClient(ai.URL), diagnoses)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body)))
				if size > limit {
					if response.Code != http.StatusRequestEntityTooLarge || samples.Count() != 0 || diagnoses.Count() != 0 || aiCalls.Load() != 0 {
						t.Fatalf("oversized request: status=%d samples=%d diagnoses=%d AI=%d", response.Code, samples.Count(), diagnoses.Count(), aiCalls.Load())
					}
				} else if endpoint == "/api/v1/diagnose" {
					items := diagnoses.List(device, 10)
					if response.Code != http.StatusOK || len(items) != 1 || items[0].DeviceID != device || aiCalls.Load() != 1 {
						t.Fatalf("valid Unicode diagnosis: status=%d items=%+v AI=%d", response.Code, items, aiCalls.Load())
					}
				} else {
					items := samples.List(device, 10)
					if response.Code != http.StatusCreated || len(items) != 1 || items[0].DeviceID != device {
						t.Fatalf("valid Unicode sample: status=%d items=%+v", response.Code, items)
					}
				}
			})
		}
	}
}

func TestJSONRequestsValidateSurrogateEscapesBeforeSideEffects(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/samples", "/api/v1/samples/batch", "/api/v1/diagnose"} {
		t.Run(endpoint, func(t *testing.T) {
			directory := t.TempDir()
			samples, err := ingest.OpenStore(filepath.Join(directory, "samples.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			defer samples.Close()
			diagnoses, err := diagnose.OpenStore(filepath.Join(directory, "diagnoses.jsonl"), 10)
			if err != nil {
				t.Fatal(err)
			}
			defer diagnoses.Close()
			engine, err := alerts.OpenStore(filepath.Join(directory, "alerts.jsonl"), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			var aiCalls atomic.Int32
			ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				aiCalls.Add(1)
				var input diagnose.Request
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
					return
				}
				writeJSON(w, diagnose.Result{DeviceID: input.DeviceID, EventID: input.EventID, Fault: "bearing_wear"})
			}))
			defer ai.Close()
			handler := httpapi.New(samples, engine, diagnose.NewClient(ai.URL), diagnoses)
			post := func(field, escaped string) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(map[string]any{
					"device_id": "motor", "event_id": "event", "metric": "vibration",
					"value": 4.8, "level": "critical", "values": make([]float64, 1024),
				})
				if err != nil {
					t.Fatal(err)
				}
				payload := strings.TrimSuffix(string(body), "}") + fmt.Sprintf(`,%q:"%s"}`, field, escaped)
				if field == "key" {
					payload = strings.TrimSuffix(string(body), "}") + fmt.Sprintf(`,"%s":"ignored"}`, escaped)
				}
				if endpoint == "/api/v1/samples/batch" {
					payload = `[{"device_id":"valid-first","metric":"v","value":4.8,"level":"critical"},` + payload + `]`
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(payload)))
				return response
			}
			for _, field := range []string{"device_id", "event_id", "unused", "key"} {
				for _, escaped := range []string{`\ud800`, `\ud801`, `\uDC00`, `\ud800x`, `\ud800\ud800`, `\ud800\u0041`, `\ud800\\udc00`, `\ud800","other":"\udc00`} {
					t.Run(field+"/"+escaped, func(t *testing.T) {
						response := post(field, escaped)
						var result map[string]string
						if response.Code != http.StatusBadRequest || json.Unmarshal(response.Body.Bytes(), &result) != nil || result["error"] == "" {
							t.Errorf("unpaired escape: status=%d body=%s", response.Code, response.Body.String())
						}
						if samples.Count() != 0 || diagnoses.Count() != 0 || len(engine.List("", true)) != 0 || aiCalls.Load() != 0 {
							t.Error("unpaired escape caused storage, alerts or analysis")
						}
						for _, name := range []string{"samples", "diagnoses", "alerts"} {
							content, err := os.ReadFile(filepath.Join(directory, name+".jsonl"))
							if err != nil || len(content) != 0 {
								t.Errorf("rejected input changed %s journal: bytes=%d err=%v", name, len(content), err)
							}
						}
					})
				}
			}
			for _, valid := range []struct{ escaped, device string }{
				{`\ud83d\ude00`, "😀"},
				{`\uD800\uDC00`, "\U00010000"},
				{`\udbff\udfff`, "\U0010ffff"},
				{`\ufffd`, "�"},
				{`\\ud800`, `\ud800`},
				{`\u005cud801`, `\ud801`},
				{`quote\"\\\ud83d\ude00`, "quote\"\\😀"},
			} {
				t.Run("valid/"+valid.escaped, func(t *testing.T) {
					response := post("device_id", valid.escaped)
					if endpoint == "/api/v1/diagnose" {
						items := diagnoses.List(valid.device, 10)
						if response.Code != http.StatusOK || len(items) != 1 || items[0].DeviceID != valid.device {
							t.Errorf("valid escape changed identity: status=%d body=%s items=%+v", response.Code, response.Body.String(), items)
						}
					} else {
						items := samples.List(valid.device, 10)
						if response.Code != http.StatusCreated || len(items) != 1 || items[0].DeviceID != valid.device {
							t.Errorf("valid escape changed identity: status=%d body=%s items=%+v", response.Code, response.Body.String(), items)
						}
					}
				})
			}
		})
	}
}
