package httpapi_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/httpapi"
	"pulse-mesh/cloud/internal/ingest"
	"pulse-mesh/cloud/internal/journal"
)

func TestFullSourceJournalRejectsWritesWithoutConsumingEvents(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/samples", "/api/v1/samples/batch", "/api/v1/diagnose"} {
		t.Run(endpoint, func(t *testing.T) {
			directory := t.TempDir()
			samplePath := filepath.Join(directory, "samples.jsonl")
			diagnosisPath := filepath.Join(directory, "diagnoses.jsonl")
			samples, err := ingest.OpenStore(samplePath)
			if err != nil {
				t.Fatal(err)
			}
			defer samples.Close()
			diagnoses, err := diagnose.OpenStore(diagnosisPath, 10)
			if err != nil {
				t.Fatal(err)
			}
			defer diagnoses.Close()
			engine, err := alerts.OpenStore(filepath.Join(directory, "alerts.jsonl"), time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			if _, err := samples.Add(ingest.Sample{DeviceID: "saved", EventID: "saved", Metric: "v", Value: 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := diagnoses.Add(diagnose.Result{DeviceID: "saved", EventID: "saved", Fault: "normal"}); err != nil {
				t.Fatal(err)
			}
			beforeSamples, beforeDiagnoses := samples.List("", 100), diagnoses.List("", 100)
			var aiCalls atomic.Int32
			ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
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
			defer ai.Close()
			handler := httpapi.New(samples, engine, diagnose.NewClient(ai.URL), diagnoses)
			sample := ingest.Sample{DeviceID: "motor-01", EventID: "capacity-retry", Metric: "v", Value: 4.8, Level: "critical"}
			var input any = sample
			path, stats := samplePath, samples.Stats
			wantSamples, wantDiagnoses, wantAlerts, wantAI := 2, 1, 1, int32(0)
			wantStatus, wantError := http.StatusCreated, "sample persistence failed"
			switch endpoint {
			case "/api/v1/samples/batch":
				second := sample
				second.DeviceID = "pump-02"
				input = []ingest.Sample{sample, second}
				wantSamples, wantAlerts, wantError = 3, 2, "batch persistence failed"
			case "/api/v1/diagnose":
				input = diagnose.Request{DeviceID: sample.DeviceID, EventID: sample.EventID, Values: make([]float64, 1024)}
				path, stats = diagnosisPath, diagnoses.Stats
				wantSamples, wantDiagnoses, wantAI = 1, 2, 3
				wantStatus, wantError = http.StatusOK, "diagnosis persistence failed"
			}
			payload, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			post := func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload)))
				return response
			}
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(path, os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			// Extend only this temporary fixture; the live store observes the real file size.
			if err := file.Truncate(journal.MaxJournalBytes); err != nil {
				t.Fatal(err)
			}
			digest := func() []byte {
				t.Helper()
				if _, err := file.Seek(0, io.SeekStart); err != nil {
					t.Fatal(err)
				}
				hash := sha256.New()
				if _, err := io.Copy(hash, file); err != nil {
					t.Fatal(err)
				}
				return hash.Sum(nil)
			}
			beforeHash := digest()
			for attempt := 0; attempt < 2; attempt++ {
				response := post()
				var body map[string]string
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if response.Code != http.StatusInsufficientStorage || body["error"] != wantError {
					t.Fatalf("full journal: status=%d body=%s", response.Code, response.Body.String())
				}
				if !reflect.DeepEqual(samples.List("", 100), beforeSamples) || !reflect.DeepEqual(diagnoses.List("", 100), beforeDiagnoses) || len(engine.List("", true)) != 0 {
					t.Fatal("capacity rejection changed records or created alerts")
				}
				if count, size, failures := stats(); count != 1 || size != journal.MaxJournalBytes || failures != 0 {
					t.Fatalf("capacity rejection stats: count=%d bytes=%d failures=%d", count, size, failures)
				}
				if _, size, failures := engine.Stats(); size != 0 || failures != 0 {
					t.Fatalf("capacity rejection wrote alerts: bytes=%d failures=%d", size, failures)
				}
			}
			if !bytes.Equal(digest(), beforeHash) {
				t.Fatal("capacity rejection changed journal bytes")
			}
			// Remove the synthetic extension, retaining every original record.
			if err := file.Truncate(int64(len(original))); err != nil {
				t.Fatal(err)
			}
			if response := post(); response.Code != wantStatus {
				t.Fatalf("retry after capacity recovery: status=%d body=%s", response.Code, response.Body.String())
			}
			if samples.Count() != wantSamples || diagnoses.Count() != wantDiagnoses || len(engine.List("", true)) != wantAlerts || aiCalls.Load() != wantAI {
				t.Fatalf("retry counts: samples=%d diagnoses=%d alerts=%d AI=%d", samples.Count(), diagnoses.Count(), len(engine.List("", true)), aiCalls.Load())
			}
			if response := post(); response.Code != http.StatusOK {
				t.Fatalf("duplicate retry: status=%d body=%s", response.Code, response.Body.String())
			}
			if samples.Count() != wantSamples || diagnoses.Count() != wantDiagnoses || len(engine.List("", true)) != wantAlerts || aiCalls.Load() != wantAI {
				t.Fatal("duplicate retry changed record counts or called AI again")
			}
		})
	}
}
