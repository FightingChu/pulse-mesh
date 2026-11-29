package ingest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/ingest"
	"pulse-mesh/cloud/internal/journal"
)

const firmwareLine = `{"device_id":"motor-01","metric":"vibration_rms","value":4.80,"level":"critical","temp_c":57.0}`

func TestDecodesFirmwareOutput(t *testing.T) {
	var s ingest.Sample
	if err := json.Unmarshal([]byte(firmwareLine), &s); err != nil {
		t.Fatalf("unmarshal firmware line: %v", err)
	}
	if s.DeviceID != "motor-01" || s.Metric != "vibration_rms" {
		t.Fatalf("unexpected identity: %+v", s)
	}
	if s.Value != 4.8 || s.Level != "critical" || s.TempC != 57.0 {
		t.Fatalf("unexpected payload: %+v", s)
	}
}

func TestAddStampsTimestamp(t *testing.T) {
	store := ingest.NewStore()
	if _, err := store.Add(ingest.Sample{DeviceID: "motor-01", Metric: "vibration_rms", Value: 1.2}); err != nil {
		t.Fatal(err)
	}

	got := store.List("motor-01", 10)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Ts.IsZero() {
		t.Fatal("timestamp was not stamped")
	}
}

func TestListFiltersAndOrdersNewestFirst(t *testing.T) {
	store := ingest.NewStore()
	store.Add(ingest.Sample{DeviceID: "motor-01", Metric: "v", Value: 1})
	store.Add(ingest.Sample{DeviceID: "pump-02", Metric: "v", Value: 2})
	store.Add(ingest.Sample{DeviceID: "motor-01", Metric: "v", Value: 3})

	got := store.List("motor-01", 10)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].Value != 3 || got[1].Value != 1 {
		t.Fatalf("expected newest first, got %+v", got)
	}

	if all := store.List("", 10); len(all) != 3 {
		t.Fatalf("unfiltered len = %d, want 3", len(all))
	}
}

func TestStoreIsBounded(t *testing.T) {
	store := ingest.NewStore()
	for i := 0; i < 10050; i++ {
		store.Add(ingest.Sample{DeviceID: "motor-01", Metric: "v", Value: float64(i)})
	}
	if got := store.Count(); got != 10000 {
		t.Fatalf("count = %d, want 10000", got)
	}
	got := store.List("motor-01", 1)
	if len(got) != 1 || got[0].Value != 10049 {
		t.Fatalf("expected last value retained, got %+v", got)
	}
}

func TestStoreDeduplicatesEventIDPerDevice(t *testing.T) {
	store := ingest.NewStore()
	first := ingest.Sample{EventID: "boot-1-0", DeviceID: "motor-01", Metric: "vibration_rms", Value: 1}
	if added, err := store.Add(first); !added || err != nil {
		t.Fatal("first event should be stored")
	}
	if added, err := store.Add(first); added || err != nil {
		t.Fatal("retry should be deduplicated")
	}
	secondDevice := first
	secondDevice.DeviceID = "pump-02"
	if added, err := store.Add(secondDevice); !added || err != nil {
		t.Fatal("same event id from another device should be stored")
	}
	if got := store.Count(); got != 2 {
		t.Fatalf("count = %d, want 2", got)
	}
}

func TestOpenStoreRestoresSamplesAndEventIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.jsonl")
	first, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatalf("open first: %v", err)
	}
	event := ingest.Sample{EventID: "boot-1-0", DeviceID: "motor-01", Metric: "vibration_rms", Value: 1.2}
	if added, err := first.Add(event); !added || err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatalf("open for simulated torn write: %v", err)
	}
	if _, err := file.WriteString(`{"event_id":"torn`); err != nil {
		t.Fatalf("append torn tail: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close simulated torn write: %v", err)
	}

	second, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer second.Close()
	if second.Count() != 1 {
		t.Fatalf("restored count = %d, want 1", second.Count())
	}
	if added, err := second.Add(event); added || err != nil {
		t.Fatalf("restored event should deduplicate, added=%v err=%v", added, err)
	}
}

func TestAddBatchDeduplicatesInsideBatchAndAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.jsonl")
	store, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	samples := []ingest.Sample{
		{EventID: "batch-1", DeviceID: "motor-01", Metric: "vibration_rms", Value: 1},
		{EventID: "batch-1", DeviceID: "motor-01", Metric: "vibration_rms", Value: 1},
		{EventID: "batch-1", DeviceID: "pump-02", Metric: "vibration_rms", Value: 2},
	}
	added, err := store.AddBatch(samples)
	if err != nil {
		t.Fatalf("add batch: %v", err)
	}
	if len(added) != 3 || !added[0] || added[1] || !added[2] {
		t.Fatalf("added = %v", added)
	}
	if got := store.Count(); got != 2 {
		t.Fatalf("count = %d, want 2", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	added, err = reopened.AddBatch(samples)
	if err != nil {
		t.Fatalf("retry batch: %v", err)
	}
	for index, wasAdded := range added {
		if wasAdded {
			t.Fatalf("event %d was added again after restart", index)
		}
	}
	if got := reopened.Count(); got != 2 {
		t.Fatalf("reopened count = %d, want 2", got)
	}
}

func TestBatchEncodingFailurePreservesJournalAndAllowsRetry(t *testing.T) {
	for _, field := range []string{"value", "timestamp"} {
		t.Run(field, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "samples.jsonl")
			store, err := ingest.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.Add(ingest.Sample{DeviceID: "motor", EventID: "saved", Metric: "v", Value: 1}); err != nil {
				t.Fatal(err)
			}
			before := store.List("", 10)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			batch := []ingest.Sample{
				{DeviceID: "motor", EventID: "first", Metric: "v", Value: 2},
				{DeviceID: "motor", EventID: "second", Metric: "v", Value: 3},
			}
			if field == "value" {
				batch[1].Value = math.NaN()
			} else {
				batch[1].Ts = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			for attempt := 0; attempt < 2; attempt++ {
				added, stored, err := store.AddBatchWithSamples(batch)
				if err == nil || len(added) != 0 || len(stored) != 0 {
					t.Fatalf("failed batch exposed successful items: added=%v stored=%v err=%v", added, stored, err)
				}
				content, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(content, original) || !reflect.DeepEqual(store.List("", 10), before) {
					t.Fatalf("attempt %d changed journal or memory: error=%v", attempt, err)
				}
				count, journalBytes, failures := store.Stats()
				if count != 1 || journalBytes != int64(len(original)) || failures != 0 || !batch[0].Ts.IsZero() {
					t.Fatalf("encoding failure changed state: count=%d bytes=%d failures=%d timestamp=%v", count, journalBytes, failures, batch[0].Ts)
				}
			}
			batch[1].Value, batch[1].Ts = 3, time.Time{}
			added, stored, err := store.AddBatchWithSamples(batch)
			if err != nil || len(added) != 2 || !added[0] || !added[1] || len(stored) != 2 {
				t.Fatalf("corrected retry was consumed by failed batch: added=%v stored=%v err=%v", added, stored, err)
			}
			want := store.List("", 10)
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			restored, err := ingest.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			if !reflect.DeepEqual(restored.List("", 10), want) || restored.Count() != 3 {
				t.Fatal("corrected batch did not survive restart")
			}
			if added, err := restored.AddBatch(batch); err != nil || len(added) != 2 || added[0] || added[1] {
				t.Fatalf("corrected batch did not deduplicate after restart: added=%v err=%v", added, err)
			}
		})
	}
}

func TestEventDeduplicationIsBoundedByRetention(t *testing.T) {
	for _, mode := range []string{"memory", "journal", "reopened"} {
		t.Run(mode, func(t *testing.T) {
			path := ""
			if mode != "memory" {
				path = filepath.Join(t.TempDir(), "samples.jsonl")
			}
			store, err := ingest.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			samples := make([]ingest.Sample, 10001)
			for index := range samples {
				samples[index] = ingest.Sample{DeviceID: "motor-01", EventID: fmt.Sprintf("event-%d", index), Metric: "v", Value: float64(index)}
			}
			if added, err := store.AddBatch(samples); err != nil || len(added) != len(samples) {
				t.Fatalf("seed samples: added=%d, err=%v", len(added), err)
			} else {
				for index, stored := range added {
					if !stored {
						t.Fatalf("seed sample %d was not stored", index)
					}
				}
			}
			if mode == "reopened" {
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				restored, err := ingest.OpenStore(path)
				if err != nil {
					t.Fatal(err)
				}
				store = restored
			}
			if got := store.Count(); got != 10000 {
				t.Fatalf("retained samples = %d, want 10000", got)
			}
			if added, err := store.Add(samples[1]); added || err != nil {
				t.Fatalf("oldest retained event retry = %v, %v", added, err)
			}
			if added, err := store.Add(samples[0]); !added || err != nil {
				t.Fatalf("evicted event retry = %v, %v", added, err)
			}
			if got := store.List("motor-01", 1); len(got) != 1 || got[0].EventID != samples[0].EventID {
				t.Fatalf("reinserted event missing from latest samples: %+v", got)
			}
			if added, err := store.Add(samples[0]); added || err != nil {
				t.Fatalf("reinserted event retry = %v, %v", added, err)
			}
			if added, err := store.Add(samples[1]); !added || err != nil {
				t.Fatalf("newly evicted event retry = %v, %v", added, err)
			}
			if got := store.Count(); got != 10000 {
				t.Fatalf("sample count after retries = %d, want 10000", got)
			}
		})
	}
}

func TestBatchReturnsStoredSamplesAcrossRetentionAndRestart(t *testing.T) {
	for _, persisted := range []bool{false, true} {
		t.Run(fmt.Sprintf("persisted=%v", persisted), func(t *testing.T) {
			path := ""
			if persisted {
				path = filepath.Join(t.TempDir(), "samples.jsonl")
			}
			store, err := ingest.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			seed := make([]ingest.Sample, 10001)
			for index := range seed {
				seed[index] = ingest.Sample{DeviceID: "motor", EventID: fmt.Sprintf("event-%d", index), Metric: "v", Value: float64(index)}
			}
			if _, err := store.AddBatch(seed); err != nil {
				t.Fatal(err)
			}
			if persisted {
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := ingest.OpenStore(path)
				if err != nil {
					t.Fatal(err)
				}
				store = reopened
			}
			original := store.List("motor", 1)[0]
			input := []ingest.Sample{original, original, seed[0], {DeviceID: "motor", Metric: "v", Value: 7}}
			input[0].Value, input[1].Value, input[2].Value = -1, -2, -3
			added, stored, err := store.AddBatchWithSamples(input)
			if err != nil || len(added) != 4 || len(stored) != 4 {
				t.Fatalf("batch result: added=%v stored=%v err=%v", added, stored, err)
			}
			if added[0] || added[1] || !added[2] || !added[3] || stored[0] != original || stored[1] != original || stored[2].Value != -3 || stored[3].Value != 7 {
				t.Fatalf("retained/evicted/anonymous result: added=%v stored=%+v", added, stored)
			}
			if input[0].Value != -1 || input[1].Value != -2 || !input[2].Ts.IsZero() || stored[2].Ts.IsZero() || stored[3].Ts.IsZero() {
				t.Fatal("input mutation or missing returned timestamps")
			}
			stored[0].Value = -99
			stored[2].Value = -99
			_, retry, err := store.AddBatchWithSamples([]ingest.Sample{original, seed[0]})
			if err != nil || len(retry) != 2 || retry[0] != original || retry[1].Value != -3 {
				t.Fatalf("returned samples alias store: %+v err=%v", retry, err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			for _, batch := range [][]ingest.Sample{nil, {original}} {
				if added, stored, err := store.AddBatchWithSamples(batch); !errors.Is(err, journal.ErrClosed) || len(added) != 0 || len(stored) != 0 {
					t.Fatalf("closed batch exposed success: added=%v stored=%v err=%v", added, stored, err)
				}
			}
		})
	}
}

func TestConcurrentBatchesReturnOneCanonicalSample(t *testing.T) {
	store := ingest.NewStore()
	const workers = 16
	results := make(chan ingest.Sample, workers)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := range workers {
		wait.Add(1)
		go func(value int) {
			defer wait.Done()
			<-start
			_, stored, err := store.AddBatchWithSamples([]ingest.Sample{{DeviceID: "motor", EventID: "same", Value: float64(value)}})
			if err != nil || len(stored) != 1 {
				t.Errorf("concurrent batch: stored=%v err=%v", stored, err)
				return
			}
			results <- stored[0]
		}(index)
	}
	close(start)
	wait.Wait()
	close(results)
	want := store.List("motor", 1)[0]
	if store.Count() != 1 || len(results) != workers {
		t.Fatalf("stored=%d results=%d", store.Count(), len(results))
	}
	for result := range results {
		if result != want {
			t.Fatalf("returned %+v, stored %+v", result, want)
		}
	}
}

func TestClosedStoreRejectsWritesAndReadinessButKeepsSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.jsonl")
	store, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	event := ingest.Sample{EventID: "close-1", DeviceID: "motor-01", Metric: "vibration", Value: 1}
	if added, err := store.Add(event); err != nil || !added {
		t.Fatalf("add = %v, %v", added, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second close = %v", err)
	}
	if err := store.Check(); !errors.Is(err, journal.ErrClosed) {
		t.Fatalf("check error = %v, want ErrClosed", err)
	}
	if added, err := store.Add(event); added || !errors.Is(err, journal.ErrClosed) {
		t.Fatalf("write after close = %v, %v", added, err)
	}
	if count := len(store.List("motor-01", 10)); count != 1 {
		t.Fatalf("cached snapshot count = %d, want 1", count)
	}
}

func TestCloseRejectsEveryBatchInBothStorageModes(t *testing.T) {
	for _, mode := range []string{"memory", "journal"} {
		t.Run(mode, func(t *testing.T) {
			path := ""
			if mode == "journal" {
				path = filepath.Join(t.TempDir(), "samples.jsonl")
			}
			store, err := ingest.OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			event := ingest.Sample{EventID: "before-close", DeviceID: "motor-01", Metric: "v", Value: 1}
			if added, err := store.Add(event); !added || err != nil {
				t.Fatalf("initial add = %v, %v", added, err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatalf("repeated close: %v", err)
			}
			for _, batch := range [][]ingest.Sample{
				nil,
				{},
				{event},
				{{EventID: "after-close", DeviceID: "motor-01", Metric: "v", Value: 2}},
			} {
				if added, err := store.AddBatch(batch); len(added) != 0 || !errors.Is(err, journal.ErrClosed) {
					t.Errorf("batch after close = %v, %v", added, err)
				}
			}
			if err := store.Check(); !errors.Is(err, journal.ErrClosed) {
				t.Errorf("readiness after close: %v", err)
			}
			if store.Count() != 1 || store.List("motor-01", 1)[0].EventID != event.EventID {
				t.Fatal("closed writes changed retained snapshot")
			}
		})
	}
}

func TestConcurrentCloseAndBatchWritesPreserveJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.jsonl")
	store, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	start := make(chan struct{})
	var workers sync.WaitGroup
	for index := 0; index < 16; index++ {
		workers.Add(1)
		go func(sequence int) {
			defer workers.Done()
			<-start
			batch := []ingest.Sample{{EventID: fmt.Sprintf("concurrent-%d", sequence), DeviceID: "motor-01", Metric: "v", Value: float64(sequence)}}
			if _, err := store.AddBatch(batch); err != nil && !errors.Is(err, journal.ErrClosed) {
				t.Errorf("concurrent write: %v", err)
			}
		}(index)
	}
	close(start)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	countAtClose := store.Count()
	workers.Wait()
	if store.Count() != countAtClose {
		t.Fatal("writes changed memory after Close returned")
	}
	reopened, err := ingest.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.Count() != countAtClose {
		t.Fatalf("journal restored %d records, want %d", reopened.Count(), countAtClose)
	}
}
