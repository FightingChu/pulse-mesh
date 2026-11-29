package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/httpapi"
	"pulse-mesh/cloud/internal/ingest"
)

func TestSampleAlertsUseFirstPersistedEventContent(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/samples", "/api/v1/samples/batch"} {
		for _, phase := range []string{"same-batch", "retry", "restart", "recover-alerts"} {
			if phase == "same-batch" && endpoint != "/api/v1/samples/batch" {
				continue
			}
			for _, originalLevel := range []string{"normal", "critical"} {
				t.Run(fmt.Sprintf("%s/%s/%s", endpoint, phase, originalLevel), func(t *testing.T) {
					directory := t.TempDir()
					openStores := func() (*ingest.Store, *alerts.Engine) {
						t.Helper()
						samples, err := ingest.OpenStore(filepath.Join(directory, "samples.jsonl"))
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { _ = samples.Close() })
						engine, err := alerts.OpenStore(filepath.Join(directory, "alerts.jsonl"), time.Hour)
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { _ = engine.Close() })
						return samples, engine
					}
					samples, engine := openStores()
					original := ingest.Sample{DeviceID: "motor-01", EventID: "same-event", Metric: "vibration", Value: 1.2, Level: originalLevel}
					changed := original
					changed.Metric, changed.Value, changed.Level = "temperature", 99, "critical"
					if originalLevel == "critical" {
						changed.Level = "normal"
					}
					post := func(records ...ingest.Sample) int {
						t.Helper()
						var input any = records
						if endpoint == "/api/v1/samples" {
							input = records[0]
						}
						payload, err := json.Marshal(input)
						if err != nil {
							t.Fatal(err)
						}
						handler := httpapi.New(samples, engine, diagnose.NewClient("http://127.0.0.1:1"), diagnose.NewStore(10))
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload)))
						return response.Code
					}
					if phase == "same-batch" {
						if status := post(original, changed); status != http.StatusCreated {
							t.Fatalf("batch status=%d", status)
						}
					} else {
						wantStatus := http.StatusCreated
						if phase == "recover-alerts" {
							if err := engine.Close(); err != nil {
								t.Fatal(err)
							}
							wantStatus = http.StatusServiceUnavailable
						}
						if status := post(original); status != wantStatus {
							t.Fatalf("initial status=%d, want %d", status, wantStatus)
						}
						if phase != "retry" {
							if err := samples.Close(); err != nil {
								t.Fatal(err)
							}
							if err := engine.Close(); err != nil {
								t.Fatal(err)
							}
							samples, engine = openStores()
						}
						if status := post(changed); status != http.StatusOK {
							t.Fatalf("retry status=%d", status)
						}
					}
					stored := samples.List("motor-01", 10)
					if len(stored) != 1 || stored[0].Metric != original.Metric || stored[0].Value != original.Value || stored[0].Level != original.Level {
						t.Fatalf("stored source changed: %+v", stored)
					}
					created := engine.List("", true)
					if originalLevel == "normal" {
						if len(created) != 0 {
							t.Fatalf("duplicate payload generated an alert for a stored normal reading: %+v", created)
						}
					} else if len(created) != 1 || created[0].Metric != original.Metric || created[0].Value != original.Value || created[0].Level != original.Level {
						t.Fatalf("alert does not match the persisted reading: %+v", created)
					}
				})
			}
		}
	}
}
