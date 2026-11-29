package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/httpapi"
	"pulse-mesh/cloud/internal/ingest"
)

func TestConcurrentDiagnosisRetriesReturnFirstStoredResult(t *testing.T) {
	for _, firstFault := range []string{"normal", "bearing_wear"} {
		t.Run(firstFault, func(t *testing.T) {
			entered := make(chan struct{}, 2)
			firstReady, secondReady := make(chan struct{}), make(chan struct{})
			releaseFirst := sync.OnceFunc(func() { close(firstReady) })
			releaseSecond := sync.OnceFunc(func() { close(secondReady) })
			var calls atomic.Int32
			ai := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				var input diagnose.Request
				if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
					t.Error(err)
					writer.WriteHeader(http.StatusBadRequest)
					return
				}
				calls.Add(1)
				entered <- struct{}{}
				fault, ready := firstFault, firstReady
				if input.Values[0] == 1 {
					fault, ready = "bearing_wear", secondReady
					if firstFault == "bearing_wear" {
						fault = "normal"
					}
				}
				<-ready
				writeJSON(writer, diagnose.Result{
					DeviceID: input.DeviceID, EventID: input.EventID, Fault: fault,
					DominantHz: 120, PeakAmplitude: input.Values[0] + 1, HighBand: 1,
				})
			}))
			defer ai.Close()
			defer releaseFirst()
			defer releaseSecond()
			path := filepath.Join(t.TempDir(), "diagnoses.jsonl")
			store, err := diagnose.OpenStore(path, 10)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			engine := alerts.New(time.Hour)
			handler := httpapi.New(ingest.NewStore(), engine, diagnose.NewClient(ai.URL), store)
			responses := [2]chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
			for index := range responses {
				values := make([]float64, 1024)
				values[0] = float64(index)
				body, err := json.Marshal(diagnose.Request{DeviceID: "motor-01", EventID: "concurrent-event", Values: values})
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/v1/diagnose", bytes.NewReader(body)))
					responses[index] <- response
				}()
			}
			for range responses {
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("both retries did not reach AI before either result was stored")
				}
			}
			var first diagnose.Result
			for index, release := range []func(){releaseFirst, releaseSecond} {
				release()
				var response *httptest.ResponseRecorder
				select {
				case response = <-responses[index]:
				case <-time.After(5 * time.Second):
					t.Fatal("diagnosis response did not complete")
				}
				var body struct {
					Diagnosis diagnose.Result `json:"diagnosis"`
					Duplicate bool            `json:"duplicate"`
					Alert     *alerts.Alert   `json:"alert"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if response.Code != http.StatusOK || body.Duplicate != (index == 1) {
					t.Fatalf("response %d: status=%d body=%s", index, response.Code, response.Body.String())
				}
				if index == 0 {
					first = body.Diagnosis
				}
				if body.Diagnosis != first || first.Fault != firstFault || first.PeakAmplitude != 1 || first.DiagnosedAt.IsZero() {
					t.Fatalf("response %d replaced the winning result: got=%+v first=%+v", index, body.Diagnosis, first)
				}
				if (body.Alert != nil) != (index == 0 && firstFault == "bearing_wear") {
					t.Fatalf("response %d produced the wrong alert: %+v", index, body.Alert)
				}
			}
			wantAlerts := 0
			if firstFault == "bearing_wear" {
				wantAlerts = 1
			}
			if calls.Load() != 2 || store.Count() != 1 || len(engine.List("", true)) != wantAlerts {
				t.Fatalf("AI=%d diagnoses=%d alerts=%d", calls.Load(), store.Count(), len(engine.List("", true)))
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			restored, err := diagnose.OpenStore(path, 10)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if got, ok := restored.Get(first.DeviceID, first.EventID); !ok || got != first || restored.Count() != 1 {
				t.Fatalf("recovered diagnosis differs from winning response: %+v found=%v", got, ok)
			}
		})
	}
}
