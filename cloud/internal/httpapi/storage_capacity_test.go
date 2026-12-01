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

func TestAlertAcknowledgementRecoversAfterJournalCapacity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	engine, err := alerts.OpenStore(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	created, err := engine.EvaluateWithError(ingest.Sample{
		DeviceID: "motor-01", EventID: "ack-capacity", Metric: "v", Value: 4.8, Level: "critical",
	})
	if err != nil || created == nil {
		t.Fatalf("seed alert = %+v, %v", created, err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.New(ingest.NewStore(), engine, diagnose.NewClient("http://127.0.0.1:1"), diagnose.NewStore(10))
	ack := func(wantStatus int) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/alerts/"+created.ID+"/ack", nil))
		var body map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code != wantStatus {
			t.Fatalf("ack status=%d body=%s, want %d", response.Code, response.Body.String(), wantStatus)
		}
		if wantStatus == http.StatusOK {
			if body["status"] != "acked" || body["id"] != created.ID {
				t.Fatalf("ack response = %v", body)
			}
		} else if body["error"] != "alert persistence failed" {
			t.Fatalf("capacity response = %v", body)
		}
	}
	list := func(query string) []alerts.Alert {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/alerts"+query, nil))
		var items []alerts.Alert
		if err := json.Unmarshal(response.Body.Bytes(), &items); err != nil || response.Code != http.StatusOK {
			t.Fatalf("list status=%d body=%s err=%v", response.Code, response.Body.String(), err)
		}
		return items
	}
	// Extend this temporary fixture without changing the existing create record.
	if err := os.Truncate(path, journal.MaxJournalBytes); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		ack(http.StatusInsufficientStorage)
		for _, query := range []string{"", "?include_acked=1"} {
			if got := list(query); !reflect.DeepEqual(got, []alerts.Alert{*created}) {
				t.Fatalf("failed acknowledgement changed alert visibility or state: %+v", got)
			}
		}
		if count, size, failures := engine.Stats(); count != 1 || size != journal.MaxJournalBytes || failures != 0 {
			t.Fatalf("failed acknowledgement stats: count=%d bytes=%d failures=%d", count, size, failures)
		}
	}
	// Remove only synthetic padding before retrying through the same engine.
	if err := os.Truncate(path, int64(len(original))); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(path); err != nil || !bytes.Equal(content, original) {
		t.Fatalf("capacity rejection changed the original create record: err=%v", err)
	}
	ack(http.StatusOK)
	confirmed := list("?include_acked=1")
	if len(confirmed) != 1 || !confirmed[0].Acked || confirmed[0].AckedAt == nil || confirmed[0].AckedAt.IsZero() {
		t.Fatalf("missing persisted acknowledgement: %+v", confirmed)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(saved, original) || bytes.Count(saved[len(original):], []byte{'\n'}) != 1 {
		t.Fatal("acknowledgement must append exactly one record and preserve the create record")
	}
	for _, reopen := range []bool{false, true} {
		if reopen {
			if err := engine.Close(); err != nil {
				t.Fatal(err)
			}
			engine, err = alerts.OpenStore(path, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			handler = httpapi.New(ingest.NewStore(), engine, diagnose.NewClient("http://127.0.0.1:1"), diagnose.NewStore(10))
		}
		ack(http.StatusOK)
		if len(list("")) != 0 || !reflect.DeepEqual(list("?include_acked=1"), confirmed) {
			t.Fatalf("reopen=%v: repeated acknowledgement changed visibility or timestamp", reopen)
		}
		if content, err := os.ReadFile(path); err != nil || !bytes.Equal(content, saved) {
			t.Fatalf("reopen=%v: repeated acknowledgement changed journal: err=%v", reopen, err)
		}
	}
}
