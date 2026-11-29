package alerts_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/ingest"
	"pulse-mesh/cloud/internal/journal"
)

func sample(level string) ingest.Sample {
	return ingest.Sample{
		DeviceID: "motor-01",
		Metric:   "vibration_rms",
		Value:    4.8,
		Level:    level,
	}
}

func TestNormalSampleCreatesNoAlert(t *testing.T) {
	engine := alerts.New(time.Minute)
	if got := engine.Evaluate(sample("normal")); got != nil {
		t.Fatalf("expected nil alert, got %+v", got)
	}
	if got := engine.Evaluate(sample("")); got != nil {
		t.Fatalf("expected nil alert for empty level, got %+v", got)
	}
}

func TestWarningCreatesAlert(t *testing.T) {
	engine := alerts.New(time.Minute)
	alert := engine.Evaluate(sample("warning"))
	if alert == nil {
		t.Fatal("expected an alert")
	}
	if alert.Level != "warning" || alert.DeviceID != "motor-01" || alert.Acked {
		t.Fatalf("unexpected alert: %+v", alert)
	}
	if alert.Message == "" || alert.ID == "" {
		t.Fatalf("alert missing fields: %+v", alert)
	}
}

func TestDedupWithinWindow(t *testing.T) {
	engine := alerts.New(time.Minute)
	if engine.Evaluate(sample("critical")) == nil {
		t.Fatal("first alert should be created")
	}
	if got := engine.Evaluate(sample("critical")); got != nil {
		t.Fatalf("duplicate should be suppressed, got %+v", got)
	}
	if got := len(engine.List("", false)); got != 1 {
		t.Fatalf("len = %d, want 1", got)
	}
}

func TestDifferentLevelIsNotDeduped(t *testing.T) {
	engine := alerts.New(time.Minute)
	engine.Evaluate(sample("warning"))
	if engine.Evaluate(sample("critical")) == nil {
		t.Fatal("critical should not be deduped against warning")
	}
	if got := len(engine.List("", false)); got != 2 {
		t.Fatalf("len = %d, want 2", got)
	}
}

func TestAckHidesFromDefaultList(t *testing.T) {
	engine := alerts.New(time.Minute)
	alert := engine.Evaluate(sample("critical"))
	if !engine.Ack(alert.ID) {
		t.Fatal("ack should succeed")
	}
	if !engine.Ack(alert.ID) {
		t.Fatal("repeated ack should be idempotent")
	}
	if got := len(engine.List("", false)); got != 0 {
		t.Fatalf("default list len = %d, want 0", got)
	}
	if got := len(engine.List("", true)); got != 1 {
		t.Fatalf("include_acked len = %d, want 1", got)
	}
	if engine.Ack("missing") {
		t.Fatal("ack of unknown id should fail")
	}
}

func TestListFiltersByDevice(t *testing.T) {
	engine := alerts.New(time.Minute)
	engine.Evaluate(sample("critical"))
	other := sample("critical")
	other.DeviceID = "pump-02"
	engine.Evaluate(other)

	if got := len(engine.List("motor-01", false)); got != 1 {
		t.Fatalf("motor len = %d, want 1", got)
	}
	if got := len(engine.List("", false)); got != 2 {
		t.Fatalf("all len = %d, want 2", got)
	}
}

func TestOpenStoreRestoresAckAndDedupState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	first, err := alerts.OpenStore(path, time.Hour)
	if err != nil {
		t.Fatalf("open first: %v", err)
	}
	created, err := first.EvaluateWithError(sample("critical"))
	if err != nil || created == nil {
		t.Fatalf("create alert = %+v, %v", created, err)
	}
	if acked, err := first.AckWithError(created.ID); err != nil || !acked {
		t.Fatalf("ack = %v, %v", acked, err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}

	second, err := alerts.OpenStore(path, time.Hour)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer second.Close()
	if got := len(second.List("", false)); got != 0 {
		t.Fatalf("open alert count = %d, want 0", got)
	}
	all := second.List("", true)
	if len(all) != 1 || !all[0].Acked || all[0].ID != created.ID {
		t.Fatalf("restored alert = %+v", all)
	}
	if duplicate, err := second.EvaluateWithError(sample("critical")); err != nil || duplicate != nil {
		t.Fatalf("dedup after restart = %+v, %v", duplicate, err)
	}
	next := sample("warning")
	createdNext, err := second.EvaluateWithError(next)
	if err != nil || createdNext == nil || createdNext.ID != "alert-2" {
		t.Fatalf("next alert = %+v, %v", createdNext, err)
	}
}

func TestClosedAlertEngineRejectsWritesAndReadiness(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	engine, err := alerts.OpenStore(path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	created, err := engine.EvaluateWithError(sample("critical"))
	if err != nil || created == nil {
		t.Fatalf("create alert = %+v, %v", created, err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if err := engine.Close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
	if err := engine.Check(); !errors.Is(err, journal.ErrClosed) {
		t.Fatalf("check error = %v, want ErrClosed", err)
	}
	if alert, err := engine.EvaluateWithError(sample("warning")); alert != nil || !errors.Is(err, journal.ErrClosed) {
		t.Fatalf("evaluate after close = %+v, %v", alert, err)
	}
	if acked, err := engine.AckWithError(created.ID); acked || !errors.Is(err, journal.ErrClosed) {
		t.Fatalf("ack after close = %v, %v", acked, err)
	}
	if got := len(engine.List("", true)); got != 1 {
		t.Fatalf("cached alerts = %d, want 1", got)
	}
}

func TestClosedAlertEngineRejectsNoopAndDuplicateWrites(t *testing.T) {
	for _, mode := range []string{"memory", "journal"} {
		t.Run(mode, func(t *testing.T) {
			path := ""
			if mode == "journal" {
				path = filepath.Join(t.TempDir(), "alerts.jsonl")
			}
			engine, err := alerts.OpenStore(path, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = engine.Close() })
			event := sample("critical")
			event.EventID = "before-close"
			created, err := engine.EvaluateWithError(event)
			if err != nil || created == nil {
				t.Fatalf("initial alert = %+v, %v", created, err)
			}
			if err := engine.Close(); err != nil {
				t.Fatal(err)
			}
			if err := engine.Close(); err != nil {
				t.Errorf("repeated close: %v", err)
			}
			for _, batch := range [][]ingest.Sample{nil, {event}, {sample("normal")}} {
				if created, err := engine.EvaluateBatchWithError(batch); len(created) != 0 || !errors.Is(err, journal.ErrClosed) {
					t.Errorf("sample batch after close = %+v, %v", created, err)
				}
			}
			for _, fault := range []string{"normal", "bearing_wear"} {
				if created, err := engine.EvaluateFaultEventWithError("motor-01", "fault-event", fault); created != nil || !errors.Is(err, journal.ErrClosed) {
					t.Errorf("fault %q after close = %+v, %v", fault, created, err)
				}
			}
			for _, batch := range [][]alerts.FaultEvent{nil, {{EventID: "fault-event", Fault: "normal"}}} {
				if created, err := engine.EvaluateFaultEventBatchWithError("motor-01", batch); len(created) != 0 || !errors.Is(err, journal.ErrClosed) {
					t.Errorf("fault batch after close = %+v, %v", created, err)
				}
			}
			for _, alertID := range []string{created.ID, "missing"} {
				if acked, err := engine.AckWithError(alertID); acked || !errors.Is(err, journal.ErrClosed) {
					t.Errorf("ack after close = %v, %v", acked, err)
				}
			}
			retained := engine.List("", true)
			if len(retained) != 1 || retained[0].Acked {
				t.Fatalf("closed writes changed snapshot: %+v", retained)
			}
			if err := engine.Check(); !errors.Is(err, journal.ErrClosed) {
				t.Errorf("readiness after close: %v", err)
			}
		})
	}
}

func TestFailedJournalWriteDoesNotConsumeAlert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	engine, err := alerts.OpenStore(path, time.Minute)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := engine.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if alert, err := engine.EvaluateWithError(sample("critical")); err == nil || alert != nil {
		t.Fatalf("closed journal write = %+v, %v; want error", alert, err)
	}

	recovered, err := alerts.OpenStore(path, time.Minute)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer recovered.Close()
	alert, err := recovered.EvaluateWithError(sample("critical"))
	if err != nil || alert == nil || alert.ID != "alert-1" {
		t.Fatalf("retry after restart = %+v, %v", alert, err)
	}
}

func TestEventIDDeduplicatesAfterWindowExpires(t *testing.T) {
	engine := alerts.New(time.Nanosecond)
	event := sampleForDevice("motor-01", "critical")
	event.EventID = "boot-1-sample-42"
	first, err := engine.EvaluateWithError(event)
	if err != nil || first == nil {
		t.Fatalf("first alert = %+v, %v", first, err)
	}
	time.Sleep(time.Millisecond)
	if retry, err := engine.EvaluateWithError(event); err != nil || retry != nil {
		t.Fatalf("retry alert = %+v, %v; want no duplicate", retry, err)
	}
}

func TestEventIDDedupRestoresAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	firstEngine, err := alerts.OpenStore(path, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	event := sampleForDevice("motor-01", "critical")
	event.EventID = "boot-1-sample-42"
	created, err := firstEngine.EvaluateWithError(event)
	if err != nil || created == nil {
		t.Fatalf("create alert = %+v, %v", created, err)
	}
	if err := firstEngine.Close(); err != nil {
		t.Fatal(err)
	}

	secondEngine, err := alerts.OpenStore(path, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	defer secondEngine.Close()
	time.Sleep(time.Millisecond)
	if retry, err := secondEngine.EvaluateWithError(event); err != nil || retry != nil {
		t.Fatalf("restart retry alert = %+v, %v; want no duplicate", retry, err)
	}
}

func TestEventDedupKeyUsesFixedLengthHash(t *testing.T) {
	key := alerts.EventDedupKey(strings.Repeat("device", 128), strings.Repeat("event", 256))
	if len(key) != sha256.Size*2 {
		t.Fatalf("event key length = %d, want %d", len(key), sha256.Size*2)
	}
	if _, err := hex.DecodeString(key); err != nil {
		t.Fatalf("event key is not hex: %v", err)
	}
}

func TestLegacyEventKeyRestoresIntoHashedIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	legacyKey := "motor-01\x00boot-legacy"
	record := map[string]any{
		"type":      "dedup",
		"event_key": legacyKey,
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	engine, err := alerts.OpenStore(path, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	event := sampleForDevice("motor-01", "critical")
	event.EventID = "boot-legacy"
	if alert := engine.Evaluate(event); alert != nil {
		t.Fatal("legacy plaintext dedup key was not restored")
	}
}

func TestBatchEvaluationDeduplicatesAndPersistsEventMarkers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	engine, err := alerts.OpenStore(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	samples := []ingest.Sample{
		{EventID: "boot-1-1", DeviceID: "motor-01", Metric: "vibration", Level: "critical", Value: 4.8},
		{EventID: "boot-1-2", DeviceID: "motor-01", Metric: "vibration", Level: "critical", Value: 4.9},
		{EventID: "boot-1-1", DeviceID: "motor-01", Metric: "vibration", Level: "critical", Value: 4.8},
	}
	created, err := engine.EvaluateBatchWithError(samples)
	if err != nil {
		t.Fatalf("evaluate batch: %v", err)
	}
	if len(created) != 1 {
		t.Fatalf("created alerts = %d, want 1", len(created))
	}
	if got := len(engine.List("", true)); got != 1 {
		t.Fatalf("stored alerts = %d, want 1", got)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := alerts.OpenStore(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, sample := range samples[:2] {
		alert, err := reopened.EvaluateWithError(sample)
		if err != nil || alert != nil {
			t.Fatalf("retry event %q created alert %+v: %v", sample.EventID, alert, err)
		}
	}
}

func TestBatchWindowSuppressionWritesAllEventMarkersOnce(t *testing.T) {
	engine := alerts.New(time.Hour)
	first := sampleForDevice("motor-01", "critical")
	first.EventID = "boot-1-first"
	if alert := engine.Evaluate(first); alert == nil {
		t.Fatal("first event should alert")
	}
	second := first
	second.EventID = "boot-1-second"
	created, err := engine.EvaluateBatchWithError([]ingest.Sample{second, second})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 0 {
		t.Fatalf("window-suppressed batch created %d alerts", len(created))
	}
}

func TestWindowSuppressedEventRemainsDeduplicatedAfterWindow(t *testing.T) {
	engine := alerts.New(5 * time.Millisecond)
	first := sampleForDevice("motor-01", "critical")
	first.EventID = "boot-1-sample-1"
	if alert := engine.Evaluate(first); alert == nil {
		t.Fatal("first event should raise alert")
	}
	suppressed := sampleForDevice("motor-01", "critical")
	suppressed.EventID = "boot-1-sample-2"
	if alert := engine.Evaluate(suppressed); alert != nil {
		t.Fatal("second event should be suppressed by time window")
	}
	time.Sleep(10 * time.Millisecond)
	if alert := engine.Evaluate(suppressed); alert != nil {
		t.Fatal("retry of suppressed source event must remain deduplicated")
	}
}

func TestWindowSuppressedEventDedupRestoresFromJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	firstEngine, err := alerts.OpenStore(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	first := sampleForDevice("motor-01", "critical")
	first.EventID = "boot-1-sample-1"
	if alert, err := firstEngine.EvaluateWithError(first); err != nil || alert == nil {
		t.Fatalf("first alert = %+v, %v", alert, err)
	}
	suppressed := sampleForDevice("motor-01", "critical")
	suppressed.EventID = "boot-1-sample-2"
	if alert, err := firstEngine.EvaluateWithError(suppressed); err != nil || alert != nil {
		t.Fatalf("suppressed event = %+v, %v", alert, err)
	}
	if err := firstEngine.Close(); err != nil {
		t.Fatal(err)
	}

	secondEngine, err := alerts.OpenStore(path, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	defer secondEngine.Close()
	time.Sleep(time.Millisecond)
	if alert, err := secondEngine.EvaluateWithError(suppressed); err != nil || alert != nil {
		t.Fatalf("suppressed retry after restart = %+v, %v", alert, err)
	}
}

func TestSeenIndexIsBoundedByAlertRetention(t *testing.T) {
	engine := alerts.New(time.Hour)
	for index := 0; index < 1100; index++ {
		device := fmt.Sprintf("motor-%04d", index)
		if alert := engine.Evaluate(sampleForDevice(device, "critical")); alert == nil {
			t.Fatalf("alert %d was unexpectedly deduplicated", index)
		}
	}
	if got := len(engine.List("", true)); got != 1000 {
		t.Fatalf("retained alerts = %d, want 1000", got)
	}
	if alert := engine.Evaluate(sampleForDevice("motor-0000", "critical")); alert == nil {
		t.Fatal("event older than the bounded retention window should no longer be deduplicated")
	}
}

func TestEventDeduplicationSurvivesRetentionEviction(t *testing.T) {
	for _, mode := range []string{"memory", "journal", "reopened"} {
		t.Run(mode, func(t *testing.T) {
			path := ""
			if mode != "memory" {
				path = filepath.Join(t.TempDir(), "alerts.jsonl")
			}
			engine, err := alerts.OpenStore(path, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = engine.Close() })
			samples := make([]ingest.Sample, 1001)
			for index := range samples {
				samples[index] = sampleForDevice(fmt.Sprintf("motor-%04d", index), "critical")
				samples[index].EventID = "same-event"
			}
			if created, err := engine.EvaluateBatchWithError(samples); err != nil || len(created) != len(samples) {
				t.Fatalf("seed alerts: created=%d, err=%v", len(created), err)
			}
			if mode == "reopened" {
				if err := engine.Close(); err != nil {
					t.Fatal(err)
				}
				restored, err := alerts.OpenStore(path, time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				engine = restored
			}
			if got := len(engine.List("", true)); got != 1000 {
				t.Fatalf("retained alerts = %d, want 1000", got)
			}
			if got := engine.List(samples[0].DeviceID, true); len(got) != 0 {
				t.Fatalf("oldest alert was not evicted: %+v", got)
			}
			if created, err := engine.EvaluateWithError(samples[0]); created != nil || err != nil {
				t.Fatalf("evicted alert event retry = %+v, %v", created, err)
			}
			if created, err := engine.EvaluateFaultEventWithError(samples[0].DeviceID, samples[0].EventID, "bearing_wear"); created != nil || err != nil {
				t.Fatalf("evicted fault event retry = %+v, %v", created, err)
			}
			fresh := samples[0]
			fresh.EventID = "new-event"
			if created, err := engine.EvaluateWithError(fresh); created == nil || err != nil {
				t.Fatalf("new event after window-index eviction = %+v, %v", created, err)
			}
		})
	}
}

func TestEventIDDeduplicatesAlertBeyondTimeWindow(t *testing.T) {
	engine := alerts.New(time.Nanosecond)
	event := sampleForDevice("motor-01", "critical")
	event.EventID = "boot-1-sample-42"
	first, err := engine.EvaluateWithError(event)
	if err != nil || first == nil {
		t.Fatalf("first alert = %+v, %v", first, err)
	}
	time.Sleep(time.Millisecond)
	if duplicate, err := engine.EvaluateWithError(event); err != nil || duplicate != nil {
		t.Fatalf("retry alert = %+v, %v; want no duplicate", duplicate, err)
	}
}

func TestEventIDDedupRestoresFromJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.jsonl")
	first, err := alerts.OpenStore(path, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	event := sampleForDevice("motor-01", "critical")
	event.EventID = "boot-1-sample-42"
	created, err := first.EvaluateWithError(event)
	if err != nil || created == nil {
		t.Fatalf("create alert = %+v, %v", created, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := alerts.OpenStore(path, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	time.Sleep(time.Millisecond)
	if duplicate, err := second.EvaluateWithError(event); err != nil || duplicate != nil {
		t.Fatalf("restarted retry = %+v, %v; want no duplicate", duplicate, err)
	}
}

func sampleForDevice(deviceID, level string) ingest.Sample {
	s := sample(level)
	s.DeviceID = deviceID
	return s
}
