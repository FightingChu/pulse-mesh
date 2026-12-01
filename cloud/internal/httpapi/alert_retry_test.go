package httpapi_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/httpapi"
	"pulse-mesh/cloud/internal/ingest"
	"pulse-mesh/cloud/internal/journal"
)

func TestRetryRestoresAlertsAfterPartialPersistence(t *testing.T) {
	for _, scenario := range []struct {
		endpoint string
		full     bool
	}{
		{"/api/v1/samples", false}, {"/api/v1/samples/batch", false}, {"/api/v1/diagnose", false},
		{"/api/v1/samples", true}, {"/api/v1/samples/batch", true}, {"/api/v1/diagnose", true},
	} {
		t.Run(fmt.Sprintf("%s/full=%v", scenario.endpoint, scenario.full), func(t *testing.T) {
			endpoint := scenario.endpoint
			directory := t.TempDir()
			alertPath := filepath.Join(directory, "alerts.jsonl")
			var aiCalls atomic.Int32
			aiServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				aiCalls.Add(1)
				var input diagnose.Request
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
					t.Error(err)
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				writeJSON(writer, diagnose.Result{DeviceID: input.DeviceID, EventID: input.EventID,
					Fault: "bearing_wear", DominantHz: 120, PeakAmplitude: 0.6, HighBand: 1})
			}))
			defer aiServer.Close()
			client := diagnose.NewClient(aiServer.URL)
			openStores := func() (*ingest.Store, *diagnose.Store, *alerts.Engine) {
				t.Helper()
				samples, err := ingest.OpenStore(filepath.Join(directory, "samples.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = samples.Close() })
				diagnoses, err := diagnose.OpenStore(filepath.Join(directory, "diagnoses.jsonl"), 10)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = diagnoses.Close() })
				engine, err := alerts.OpenStore(filepath.Join(directory, "alerts.jsonl"), time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = engine.Close() })
				return samples, diagnoses, engine
			}
			closeStores := func(samples *ingest.Store, diagnoses *diagnose.Store, engine *alerts.Engine) {
				t.Helper()
				for _, closeStore := range []func() error{samples.Close, diagnoses.Close, engine.Close} {
					if err := closeStore(); err != nil {
						t.Fatal(err)
					}
				}
			}
			readJournal := func(name string) []byte {
				t.Helper()
				content, err := os.ReadFile(filepath.Join(directory, name+".jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				return content
			}
			alertDigest := func() []byte {
				t.Helper()
				file, err := os.Open(alertPath)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				hash := sha256.New()
				if _, err := io.Copy(hash, file); err != nil {
					t.Fatal(err)
				}
				return hash.Sum(nil)
			}
			sample := ingest.Sample{DeviceID: "motor-01", EventID: "retry-event", Metric: "vibration_rms", Value: 4.8, Level: "critical"}
			var input any = sample
			wantSamples, wantDiagnoses, wantAlerts, wantAI := 1, 0, 1, int32(0)
			wantError := "sample persistence failed"
			switch endpoint {
			case "/api/v1/samples/batch":
				second := sample
				second.DeviceID = "pump-02"
				input = []ingest.Sample{sample, second}
				wantSamples, wantAlerts = 2, 2
				wantError = "batch persistence failed"
			case "/api/v1/diagnose":
				input = diagnose.Request{DeviceID: sample.DeviceID, EventID: sample.EventID, Values: make([]float64, 1024)}
				wantSamples, wantDiagnoses, wantAI = 0, 1, 1
				wantError = "alert persistence failed"
			}
			payload, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			var savedSamples, savedDiagnoses, savedAlerts []byte
			var samples *ingest.Store
			var diagnoses *diagnose.Store
			var engine *alerts.Engine
			for _, phase := range []string{"unavailable", "recovered", "reopened"} {
				if phase != "recovered" || !scenario.full {
					samples, diagnoses, engine = openStores()
				}
				var fullDigest []byte
				var wantBytes int64
				failureStatus := http.StatusServiceUnavailable
				if phase == "unavailable" {
					if scenario.full {
						// Extend only the empty temporary journal; keep the engine open for recovery.
						if err := os.Truncate(alertPath, journal.MaxJournalBytes); err != nil {
							t.Fatal(err)
						}
						wantBytes, failureStatus = journal.MaxJournalBytes, http.StatusInsufficientStorage
						fullDigest = alertDigest()
					} else if err := engine.Close(); err != nil {
						t.Fatal(err)
					}
				}
				handler := httpapi.New(samples, engine, client, diagnoses)
				for attempt := 0; attempt < 2; attempt++ {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload)))
					var body struct {
						Error      string          `json:"error"`
						Duplicate  bool            `json:"duplicate"`
						Stored     int             `json:"stored"`
						Duplicates int             `json:"duplicates"`
						Alert      *alerts.Alert   `json:"alert"`
						Alerts     []alerts.Alert  `json:"alerts"`
						Diagnosis  diagnose.Result `json:"diagnosis"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					if samples.Count() != wantSamples || diagnoses.Count() != wantDiagnoses || aiCalls.Load() != wantAI {
						t.Fatalf("%s attempt %d: samples=%d diagnoses=%d AI=%d", phase, attempt, samples.Count(), diagnoses.Count(), aiCalls.Load())
					}
					if phase == "unavailable" {
						if response.Code != failureStatus || body.Error != wantError || len(engine.List("", true)) != 0 {
							t.Fatalf("failed alert write was acknowledged: status=%d body=%s", response.Code, response.Body.String())
						}
						if scenario.full {
							if count, size, failures := engine.Stats(); count != 0 || size != wantBytes || failures != 0 {
								t.Fatalf("full alert journal stats: records=%d bytes=%d failures=%d", count, size, failures)
							}
						} else if len(readJournal("alerts")) != 0 {
							t.Fatal("closed alert journal changed")
						}
						if attempt == 0 {
							savedSamples, savedDiagnoses = readJournal("samples"), readJournal("diagnoses")
						}
					} else {
						if response.Code != http.StatusOK || len(engine.List("", true)) != wantAlerts {
							t.Fatalf("%s retry: status=%d alerts=%d body=%s", phase, response.Code, len(engine.List("", true)), response.Body.String())
						}
						if endpoint == "/api/v1/samples/batch" {
							if body.Stored != 0 || body.Duplicates != wantSamples {
								t.Fatalf("batch retry stored duplicate samples: %+v", body)
							}
						} else if !body.Duplicate {
							t.Fatalf("retry did not report duplicate: %+v", body)
						}
						created := len(body.Alerts)
						if body.Alert != nil {
							created++
						}
						wantCreated := 0
						if phase == "recovered" && attempt == 0 {
							wantCreated = wantAlerts
							savedAlerts = readJournal("alerts")
						}
						if created != wantCreated || !bytes.Equal(readJournal("alerts"), savedAlerts) {
							t.Fatalf("%s attempt %d: created=%d, want %d; alert journal must stabilize after recovery", phase, attempt, created, wantCreated)
						}
						if endpoint == "/api/v1/diagnose" && (body.Diagnosis.EventID != sample.EventID || body.Diagnosis.Fault != "bearing_wear") {
							t.Fatalf("retry changed persisted diagnosis: %+v", body.Diagnosis)
						}
					}
					if !bytes.Equal(readJournal("samples"), savedSamples) || !bytes.Equal(readJournal("diagnoses"), savedDiagnoses) {
						t.Fatalf("%s attempt %d changed persisted source records", phase, attempt)
					}
				}
				if phase == "unavailable" && scenario.full {
					if !bytes.Equal(alertDigest(), fullDigest) {
						t.Fatal("capacity rejection changed alert journal bytes")
					}
					// Remove only synthetic padding; retry through the same engine and dedup indexes.
					if err := os.Truncate(alertPath, 0); err != nil {
						t.Fatal(err)
					}
				} else {
					closeStores(samples, diagnoses, engine)
				}
			}
		})
	}
}
