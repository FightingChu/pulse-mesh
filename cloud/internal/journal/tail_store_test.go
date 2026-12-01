package journal_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/ingest"
)

func TestStoresRestoreRecordsAtTailValidationLimit(t *testing.T) {
	const limit = 2 * 1024 * 1024
	for _, scenario := range []struct {
		name   string
		record string
		open   func(string) (int, error)
	}{
		{"samples", `{"device_id":"motor-01","event_id":"boundary","metric":"vibration","value":1,"padding":""}`, func(path string) (int, error) {
			store, err := ingest.OpenStore(path)
			if err != nil {
				return 0, err
			}
			defer store.Close()
			return store.Count(), nil
		}},
		{"diagnoses", `{"device_id":"motor-01","event_id":"boundary","fault":"normal","padding":""}`, func(path string) (int, error) {
			store, err := diagnose.OpenStore(path, 10)
			if err != nil {
				return 0, err
			}
			defer store.Close()
			return store.Count(), nil
		}},
		{"alerts", `{"type":"create","alert":{"id":"alert-1","device_id":"motor-01","event_id":"boundary","level":"critical"},"padding":""}`, func(path string) (int, error) {
			store, err := alerts.OpenStore(path, time.Minute)
			if err != nil {
				return 0, err
			}
			defer store.Close()
			return len(store.List("motor-01", true)), nil
		}},
	} {
		for _, size := range []int{limit - 1, limit, limit + 1} {
			for _, delimited := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/bytes=%d/newline=%v", scenario.name, size, delimited), func(t *testing.T) {
					record := strings.TrimSuffix(scenario.record, `"}`) + strings.Repeat("x", size-len(scenario.record)) + `"}`
					original := record
					if delimited {
						original += "\n"
					}
					path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
					if err := os.WriteFile(path, []byte(original), 0600); err != nil {
						t.Fatal(err)
					}
					count, openErr := scenario.open(path)
					want := original
					if size <= limit {
						want = record + "\n"
						if openErr != nil || count != 1 {
							t.Errorf("restore at accepted record size: count=%d err=%v", count, openErr)
						}
						if count, err := scenario.open(path); err != nil || count != 1 {
							t.Errorf("reopen repaired record: count=%d err=%v", count, err)
						}
					} else if openErr == nil {
						t.Error("store accepted oversized record")
					}
					content, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if string(content) != want {
						t.Errorf("journal changed unexpectedly: got %d bytes, want %d", len(content), len(want))
					}
				})
			}
		}
	}
}

func TestStoresRejectOversizedTailWithoutLosingData(t *testing.T) {
	for _, scenario := range []struct {
		name string
		open func(string) error
	}{
		{"samples", func(path string) error {
			store, err := ingest.OpenStore(path)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"diagnoses", func(path string) error {
			store, err := diagnose.OpenStore(path, 10)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"alerts", func(path string) error {
			store, err := alerts.OpenStore(path, time.Minute)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
			original := []byte(`{"padding":"` + strings.Repeat("x", 2*1024*1024) + `"}`)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err := scenario.open(path); err == nil {
				t.Error("store opened successfully after an unvalidated oversized tail")
			}
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(content, original) {
				t.Errorf("store initialization changed journal: got %d bytes, want %d", len(content), len(original))
			}
		})
	}
}

func TestStoresRejectNullRecordsWithoutChangingJournal(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		record string
		open   func(string) error
	}{
		{"samples", `{"device_id":"motor-01","event_id":"saved","metric":"vibration","value":0}`, func(path string) error {
			store, err := ingest.OpenStore(path)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"diagnoses", `{"device_id":"motor-01","event_id":"saved","fault":"normal","peak_amplitude":0}`, func(path string) error {
			store, err := diagnose.OpenStore(path, 10)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"alerts", `{"type":"create","alert":{"id":"alert-1","device_id":"motor-01","value":0}}`, func(path string) error {
			store, err := alerts.OpenStore(path, time.Minute)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
	} {
		for _, invalid := range []string{"null", " \t null \t ", "[]", "0", `"record"`} {
			for _, position := range []string{"only", "first", "last"} {
				t.Run(fmt.Sprintf("%s/%s/%s", scenario.name, invalid, position), func(t *testing.T) {
					original := invalid + "\n"
					if position == "first" {
						original += scenario.record + "\n"
					} else if position == "last" {
						original = scenario.record + "\n" + original
					}
					path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
					if err := os.WriteFile(path, []byte(original), 0600); err != nil {
						t.Fatal(err)
					}
					if err := scenario.open(path); err == nil {
						t.Error("non-object journal record was accepted")
					}
					content, err := os.ReadFile(path)
					if err != nil || string(content) != original {
						t.Errorf("rejected journal changed: content=%q err=%v", content, err)
					}
				})
			}
		}
		t.Run(scenario.name+"/zero-valued-object", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
			original := "\n \t" + scenario.record + "\t \n\n"
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if err := scenario.open(path); err != nil {
				t.Fatalf("valid zero-valued record rejected: %v", err)
			}
		})
	}
}

func TestStoresPreserveCompleteTailWithNonJSONWhitespace(t *testing.T) {
	for _, scenario := range []struct {
		name, record string
		open         func(string) error
	}{
		{"samples", `{"device_id":"motor-01","event_id":"saved","metric":"v","value":1}`, func(path string) error {
			store, err := ingest.OpenStore(path)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"diagnoses", `{"device_id":"motor-01","event_id":"saved","fault":"normal"}`, func(path string) error {
			store, err := diagnose.OpenStore(path, 10)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"alerts", `{"type":"create","alert":{"id":"alert-1","device_id":"motor-01"}}`, func(path string) error {
			store, err := alerts.OpenStore(path, time.Minute)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
	} {
		for _, whitespace := range []string{"\v", "\f", "\u00a0", "\u2003"} {
			for _, leading := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/space=%x/leading=%v", scenario.name, whitespace, leading), func(t *testing.T) {
					tail := scenario.record + whitespace
					if leading {
						tail = whitespace + scenario.record
					}
					original := []byte(scenario.record + "\n" + tail)
					path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
					if err := os.WriteFile(path, original, 0600); err != nil {
						t.Fatal(err)
					}
					for attempt := 0; attempt < 2; attempt++ {
						if err := scenario.open(path); err == nil {
							t.Fatal("invalid whitespace was accepted or its complete record was discarded")
						}
						content, err := os.ReadFile(path)
						if err != nil || !bytes.Equal(content, original) {
							t.Fatalf("rejected tail changed on attempt %d: got=%q want=%q err=%v", attempt, content, original, err)
						}
					}
				})
			}
		}
	}
}

func omitFinalDelimiter(t *testing.T, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(content, []byte{'\n'}) {
		t.Fatal("fixture does not end with a delimiter")
	}
	if err := os.WriteFile(path, content[:len(content)-1], 0600); err != nil {
		t.Fatal(err)
	}
}

func TestStoresRestoreSingleRecordWithoutNewline(t *testing.T) {
	t.Run("samples", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "samples.jsonl")
		store, err := ingest.OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		event := ingest.Sample{EventID: "first", DeviceID: "motor-01", Metric: "vibration_rms", Value: 1.2}
		if added, err := store.Add(event); !added || err != nil {
			t.Fatalf("initial write = %v, %v", added, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		omitFinalDelimiter(t, path)
		restored, err := ingest.OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer restored.Close()
		items := restored.List("motor-01", 1)
		if len(items) != 1 || items[0].EventID != event.EventID || items[0].Value != event.Value {
			t.Fatalf("restored samples = %+v", items)
		}
		if added, err := restored.Add(event); added || err != nil {
			t.Fatalf("duplicate after recovery = %v, %v", added, err)
		}
	})
	t.Run("diagnoses", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "diagnoses.jsonl")
		store, err := diagnose.OpenStore(path, 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		event := diagnose.Result{DeviceID: "motor-01", EventID: "first", Fault: "bearing_wear"}
		if added, err := store.Add(event); !added || err != nil {
			t.Fatalf("initial write = %v, %v", added, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		omitFinalDelimiter(t, path)
		restored, err := diagnose.OpenStore(path, 10)
		if err != nil {
			t.Fatal(err)
		}
		defer restored.Close()
		result, found := restored.Get(event.DeviceID, event.EventID)
		if !found || result.Fault != event.Fault {
			t.Fatalf("restored diagnosis = %+v, found=%v", result, found)
		}
		if added, err := restored.Add(event); added || err != nil {
			t.Fatalf("duplicate after recovery = %v, %v", added, err)
		}
	})
	t.Run("alerts", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "alerts.jsonl")
		engine, err := alerts.OpenStore(path, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		event := ingest.Sample{EventID: "first", DeviceID: "motor-01", Metric: "vibration_rms", Level: "critical", Value: 4.8}
		created, err := engine.EvaluateWithError(event)
		if created == nil || err != nil {
			t.Fatalf("initial alert = %+v, %v", created, err)
		}
		if err := engine.Close(); err != nil {
			t.Fatal(err)
		}
		omitFinalDelimiter(t, path)
		restored, err := alerts.OpenStore(path, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		defer restored.Close()
		items := restored.List(event.DeviceID, true)
		if len(items) != 1 || items[0].ID != created.ID || items[0].EventID != event.EventID {
			t.Fatalf("restored alerts = %+v", items)
		}
		if duplicate, err := restored.EvaluateWithError(event); duplicate != nil || err != nil {
			t.Fatalf("duplicate after recovery = %+v, %v", duplicate, err)
		}
	})
}
