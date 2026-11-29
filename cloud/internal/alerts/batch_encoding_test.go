package alerts_test

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/ingest"
)

func TestBatchEncodingFailurePreservesAlertState(t *testing.T) {
	for _, invalid := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(fmt.Sprint(invalid), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "alerts.jsonl")
			engine, err := alerts.OpenStore(path, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			seed := ingest.Sample{DeviceID: "existing", EventID: "seed", Metric: "vibration", Level: "critical", Value: 4.8}
			if created, err := engine.EvaluateWithError(seed); err != nil || created == nil || created.ID != "alert-1" {
				t.Fatalf("seed alert = %+v, %v", created, err)
			}
			before := engine.List("", true)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			batch := []ingest.Sample{
				{DeviceID: "existing", EventID: "suppressed", Metric: "vibration", Level: "critical", Value: 4.9},
				{DeviceID: "first", EventID: "new-1", Metric: "vibration", Level: "critical", Value: 5},
				{DeviceID: "last", EventID: "new-2", Metric: "vibration", Level: "critical", Value: invalid},
			}
			if created, err := engine.EvaluateBatchWithError(batch); err == nil || len(created) != 0 {
				t.Fatalf("unencodable batch = %+v, %v; want failure without alerts", created, err)
			}
			if got := engine.List("", true); !reflect.DeepEqual(got, before) {
				t.Fatalf("failed batch changed alerts: %+v", got)
			}
			content, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(content, original) {
				t.Fatalf("failed batch changed journal: bytes=%d err=%v", len(content), err)
			}
			if count, size, failures := engine.Stats(); count != len(before) || size != int64(len(original)) || failures != 0 {
				t.Fatalf("stats after encoding error: count=%d bytes=%d writeFailures=%d", count, size, failures)
			}

			// A different level bypasses the seed's time window, exposing a leaked event marker.
			batch[0].Level = "warning"
			batch[2].Value = 6
			created, err := engine.EvaluateBatchWithError(batch)
			if err != nil || len(created) != len(batch) {
				t.Fatalf("corrected retry = %+v, %v", created, err)
			}
			for index, alert := range created {
				if alert.ID != fmt.Sprintf("alert-%d", index+2) || alert.EventID != batch[index].EventID || alert.DeviceID != batch[index].DeviceID || alert.Level != batch[index].Level || alert.Value != batch[index].Value {
					t.Errorf("retry alert %d differs from input or consumed an ID: %+v", index, alert)
				}
			}
			snapshot := engine.List("", true)
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := alerts.OpenStore(path, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			if got := reopened.List("", true); !reflect.DeepEqual(got, snapshot) {
				t.Fatalf("restored alerts differ: got=%+v want=%+v", got, snapshot)
			}
			if duplicates, err := reopened.EvaluateBatchWithError(batch); err != nil || len(duplicates) != 0 {
				t.Fatalf("restored retry duplicated alerts: %+v, %v", duplicates, err)
			}
			content, err = os.ReadFile(path)
			if err != nil || !bytes.Equal(content, saved) {
				t.Fatalf("duplicate retry changed journal: bytes=%d err=%v", len(content), err)
			}
		})
	}
}
