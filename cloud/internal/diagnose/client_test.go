package diagnose_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/journal"
)

func TestDiagnoseSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/spectrum" {
			t.Errorf("path = %q, want /spectrum", r.URL.Path)
		}
		var req diagnose.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		if req.DeviceID != "motor-01" || len(req.Values) != 8 {
			t.Errorf("unexpected request: %+v", req)
		}
		if req.EventID != "boot-1-spectrum-0" {
			t.Errorf("event_id = %q", req.EventID)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id":       req.EventID,
			"device_id":      req.DeviceID,
			"dominant_hz":    25.0,
			"peak_amplitude": 1.25,
			"low_band":       0.2,
			"mid_band":       0.7,
			"high_band":      0.1,
			"fault":          "imbalance",
		})
	}))
	defer server.Close()

	client := diagnose.NewClient(server.URL)
	result, err := client.Diagnose(context.Background(), diagnose.Request{
		EventID:  "boot-1-spectrum-0",
		DeviceID: "motor-01",
		Values:   []float64{1, 2, 3, 4, 5, 6, 7, 8},
	})
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if result.Fault != "imbalance" || result.DeviceID != "motor-01" || result.EventID != "boot-1-spectrum-0" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.DiagnosedAt.IsZero() {
		t.Fatal("diagnosed_at was not stamped")
	}
	if result.DominantHz != 25 || result.PeakAmplitude != 1.25 || result.LowBand != 0.2 || result.MidBand != 0.7 || result.HighBand != 0.1 {
		t.Fatalf("spectrum features were changed: %+v", result)
	}
}

func TestDiagnosePreservesValidUnicodeIdentities(t *testing.T) {
	const identity = "电机-\ufffd-😀-\\ud800"
	for _, escaped := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			payload, err := json.Marshal(diagnose.Result{DeviceID: identity, EventID: identity, Fault: "normal"})
			if err != nil {
				t.Error(err)
				return
			}
			if escaped {
				payload = bytes.ReplaceAll(payload, []byte(`电机-�-😀-\\ud800`), []byte(`\u7535\u673a-\ufffd-\ud83d\ude00-\\ud800`))
			}
			_, _ = writer.Write(payload)
		}))
		result, err := diagnose.NewClient(server.URL).Diagnose(context.Background(), diagnose.Request{
			DeviceID: identity, EventID: identity, Values: []float64{0},
		})
		server.Close()
		if err != nil {
			t.Fatalf("valid Unicode response (escaped=%v): %v", escaped, err)
		}
		if result.DeviceID != identity || result.EventID != identity || result.Fault != "normal" {
			t.Fatalf("Unicode identity changed (escaped=%v): %+v", escaped, result)
		}
	}
}

func TestDiagnosePropagatesAIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "values length must be a power of two"})
	}))
	defer server.Close()

	client := diagnose.NewClient(server.URL)
	_, err := client.Diagnose(context.Background(), diagnose.Request{DeviceID: "motor-01", Values: []float64{1, 2, 3}})
	if err == nil {
		t.Fatal("expected error")
	}
	if err.Error() != "ai service: values length must be a power of two" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDiagnoseRejectsMismatchedAIResponse(t *testing.T) {
	cases := []struct {
		name string
		body any
	}{
		{"device mismatch", diagnose.Result{DeviceID: "pump-02", EventID: "boot-1-spectrum-0", Fault: "normal"}},
		{"missing event", diagnose.Result{DeviceID: "motor-01", Fault: "normal"}},
		{"unknown fault", diagnose.Result{DeviceID: "motor-01", EventID: "boot-1-spectrum-0", Fault: "unknown"}},
		{"band sum exceeds one", diagnose.Result{DeviceID: "motor-01", EventID: "boot-1-spectrum-0", Fault: "normal", LowBand: 0.8, MidBand: 0.5}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(testCase.body)
			}))
			defer server.Close()
			client := diagnose.NewClient(server.URL)
			request := diagnose.Request{EventID: "boot-1-spectrum-0", DeviceID: "motor-01", Values: []float64{1, 2}}
			if _, err := client.Diagnose(context.Background(), request); err == nil {
				t.Fatal("expected malformed AI response rejection")
			}
		})
	}
}

func TestDiagnoseRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"device_id":"motor-01","fault":"normal","padding":"`))
		_, _ = w.Write(make([]byte, 1<<20))
		_, _ = w.Write([]byte(`"}`))
	}))
	defer server.Close()
	client := diagnose.NewClient(server.URL)
	request := diagnose.Request{EventID: "boot-1-spectrum-0", DeviceID: "motor-01", Values: []float64{1}}
	if _, err := client.Diagnose(context.Background(), request); err == nil {
		t.Fatal("expected oversized response rejection")
	}
}

func TestDiagnoseBoundsIndividualBandRatios(t *testing.T) {
	for _, band := range []string{"low_band", "mid_band", "high_band"} {
		for _, ratio := range []float64{-0.0001, 0, 0.5, 1, math.Nextafter(1, 2), 1.04} {
			payload := map[string]any{
				"device_id": "motor-01", "event_id": "band-range", "fault": "normal",
				"dominant_hz": 0, "peak_amplitude": 0,
				"low_band": 0, "mid_band": 0, "high_band": 0,
			}
			payload[band] = ratio
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				_ = json.NewEncoder(writer).Encode(payload)
			}))
			client := diagnose.NewClient(server.URL)
			result, err := client.Diagnose(context.Background(), diagnose.Request{
				DeviceID: "motor-01", EventID: "band-range", Values: []float64{0},
			})
			server.Close()
			if ratio < 0 || ratio > 1 {
				if err == nil {
					t.Errorf("accepted %s=%v: %+v", band, ratio, result)
				}
				continue
			}
			if err != nil {
				t.Fatalf("rejected valid %s=%v: %v", band, ratio, err)
			}
			actual := map[string]float64{"low_band": result.LowBand, "mid_band": result.MidBand, "high_band": result.HighBand}
			if actual[band] != ratio {
				t.Errorf("changed %s=%v to %v", band, ratio, actual[band])
			}
		}
	}
}

func TestDiagnosePreservesRoundedBandTotalTolerance(t *testing.T) {
	want := diagnose.Result{
		DeviceID: "motor-01", Fault: "bearing_wear",
		DominantHz: 120, PeakAmplitude: 0.6,
		LowBand: 0.3334, MidBand: 0.3334, HighBand: 0.3333,
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(want)
	}))
	defer server.Close()
	result, err := diagnose.NewClient(server.URL).Diagnose(context.Background(), diagnose.Request{
		DeviceID: "motor-01", Values: []float64{0},
	})
	if err != nil {
		t.Fatalf("rounded band sum was rejected: %v", err)
	}
	if result.LowBand != want.LowBand || result.MidBand != want.MidBand || result.HighBand != want.HighBand {
		t.Fatalf("rounded bands changed: %+v", result)
	}
}

func TestDiagnoseBoundsDominantFrequencyBySamplingRate(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		rate, peak  float64
		wantFailure bool
	}{
		{"zero spectrum", 1000, 0, false},
		{"Nyquist", 1000, 500, false},
		{"rounded down", 240.009, 120, false},
		{"rounded up", 240.011, 120.01, false},
		{"rounding midpoint", 240.03, 120.02, false},
		{"large finite rate", 1e308, 5e307, false},
		{"one reporting step beyond Nyquist", 1000, 500.01, true},
		{"beyond rounded Nyquist", 240.011, 120.02, true},
		{"impossible frequency", 1000, 1000, true},
		{"extreme impossible frequency", 1e308, 1e308, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				_ = json.NewEncoder(writer).Encode(diagnose.Result{
					DeviceID: "motor-01", Fault: "normal", DominantHz: scenario.peak,
				})
			}))
			defer server.Close()
			result, err := diagnose.NewClient(server.URL).Diagnose(context.Background(), diagnose.Request{
				DeviceID: "motor-01", Values: []float64{1, -1}, SampleRateHz: scenario.rate,
			})
			if scenario.wantFailure {
				if err == nil || !strings.Contains(err.Error(), "Nyquist") {
					t.Fatalf("impossible frequency result=%+v err=%v", result, err)
				}
			} else if err != nil || result.DominantHz != scenario.peak {
				t.Fatalf("valid reported frequency result=%+v err=%v", result, err)
			}
		})
	}
}

func TestDiagnoseAllowsResponseAtSizeLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"device_id":"motor-01","event_id":"event-1","fault":"normal","dominant_hz":0,"peak_amplitude":0,"low_band":0,"mid_band":0,"high_band":0,"padding":""}`
		body = strings.TrimSuffix(body, `"}`) + strings.Repeat("x", (1<<20)-len(body)) + `"}`
		payload := []byte(body)
		if len(payload) > 1<<20 {
			t.Fatalf("test response length %d exceeds target", len(payload))
		}
		payload = append(payload, bytes.Repeat([]byte{' '}, (1<<20)-len(payload))...)
		if _, err := w.Write(payload); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()
	client := diagnose.NewClient(server.URL)
	request := diagnose.Request{DeviceID: "motor-01", EventID: "event-1", Values: []float64{1}}
	result, err := client.Diagnose(context.Background(), request)
	if err != nil {
		t.Fatalf("exact-limit valid response was rejected: %v", err)
	}
	if result.DeviceID != "motor-01" || result.EventID != "event-1" || result.Fault != "normal" {
		t.Fatalf("unexpected exact-limit result: %+v", result)
	}
}

func TestCircuitOpensAndAllowsSingleRecoveryProbe(t *testing.T) {
	var calls atomic.Int32
	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(diagnose.Result{DeviceID: "motor-01", EventID: "", Fault: "normal"})
	}))
	defer server.Close()

	client := diagnose.NewClientWithBreaker(server.URL, time.Second, 2, 40*time.Millisecond)
	request := diagnose.Request{DeviceID: "motor-01", Values: []float64{1, 2, 3, 4}}
	for i := 0; i < 2; i++ {
		if _, err := client.Diagnose(context.Background(), request); err == nil {
			t.Fatal("expected AI unavailable error")
		}
	}
	if _, err := client.Diagnose(context.Background(), request); err != diagnose.ErrCircuitOpen {
		t.Fatalf("third error = %v, want circuit open", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("AI calls while open = %d, want 2", got)
	}

	time.Sleep(50 * time.Millisecond)
	healthy.Store(true)
	if _, err := client.Diagnose(context.Background(), request); err != nil {
		t.Fatalf("recovery probe: %v", err)
	}
	if _, err := client.Diagnose(context.Background(), request); err != nil {
		t.Fatalf("request after recovery: %v", err)
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("total AI calls = %d, want 4", got)
	}
}

func TestClientDoesNotTripCircuitOnAIValidationError(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid waveform"}`))
	}))
	defer server.Close()
	client := diagnose.NewClientWithBreaker(server.URL, time.Second, 1, time.Second)
	request := diagnose.Request{DeviceID: "motor-01", Values: []float64{1}}
	for i := 0; i < 2; i++ {
		if _, err := client.Diagnose(context.Background(), request); err == nil {
			t.Fatal("expected validation error")
		}
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("validation errors opened the circuit, calls=%d", got)
	}
}

func TestCallerCancellationDoesNotTripCircuit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request diagnose.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		_ = json.NewEncoder(w).Encode(diagnose.Result{
			EventID:  request.EventID,
			DeviceID: "motor-01",
			Fault:    "normal",
		})
	}))
	defer server.Close()
	client := diagnose.NewClientWithBreaker(server.URL, time.Second, 1, time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := diagnose.Request{EventID: "cancelled", DeviceID: "motor-01", Values: []float64{1}}
	if _, err := client.Diagnose(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel error = %v, want context canceled", err)
	}

	request.EventID = "healthy"
	result, err := client.Diagnose(context.Background(), request)
	if err != nil {
		t.Fatalf("valid request after cancellation: %v", err)
	}
	if result.Fault != "normal" {
		t.Fatalf("result = %+v", result)
	}
	if calls.Load() != 1 {
		t.Fatalf("AI calls = %d, want 1", calls.Load())
	}
}

func TestCancelledRecoveryProbeDoesNotCloseCircuit(t *testing.T) {
	var healthy atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req diagnose.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(diagnose.Result{EventID: req.EventID, DeviceID: req.DeviceID, Fault: "normal"})
	}))
	defer server.Close()
	client := diagnose.NewClientWithBreaker(server.URL, time.Second, 1, 20*time.Millisecond)
	request := diagnose.Request{EventID: "event-1", DeviceID: "motor-01", Values: []float64{1}}

	if _, err := client.Diagnose(context.Background(), request); err == nil {
		t.Fatal("initial unavailable call should fail")
	}
	time.Sleep(25 * time.Millisecond)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Diagnose(cancelled, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("probe error = %v, want context canceled", err)
	}
	if _, err := client.Diagnose(context.Background(), request); err == nil {
		t.Fatal("probe against unhealthy AI should fail and reopen circuit")
	}
	if _, err := client.Diagnose(context.Background(), request); !errors.Is(err, diagnose.ErrCircuitOpen) {
		t.Fatalf("circuit error = %v, want open", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("AI calls = %d, want 2", got)
	}

	healthy.Store(true)
	time.Sleep(25 * time.Millisecond)
	if _, err := client.Diagnose(context.Background(), request); err != nil {
		t.Fatalf("healthy recovery probe: %v", err)
	}
}

func TestStoreIsBoundedAndNewestFirst(t *testing.T) {
	store := diagnose.NewStore(3)
	for i := 0; i < 5; i++ {
		store.Add(diagnose.Result{DeviceID: "motor-01", Fault: "normal"})
	}
	if got := store.Count(); got != 3 {
		t.Fatalf("count = %d, want 3", got)
	}
	if got := len(store.List("motor-01", 10)); got != 3 {
		t.Fatalf("list len = %d, want 3", got)
	}
	if got := len(store.List("pump-02", 10)); got != 0 {
		t.Fatalf("filtered len = %d, want 0", got)
	}
}

func TestStoreDeduplicatesAndGetsEvent(t *testing.T) {
	store := diagnose.NewStore(10)
	result := diagnose.Result{DeviceID: "motor-01", EventID: "boot-1-spectrum-0", Fault: "bearing_wear"}
	if added, err := store.Add(result); !added || err != nil {
		t.Fatal("first result should be stored")
	}
	if added, err := store.Add(result); added || err != nil {
		t.Fatal("retry should be deduplicated")
	}
	got, ok := store.Get("motor-01", "boot-1-spectrum-0")
	if !ok || got.Fault != "bearing_wear" {
		t.Fatalf("get = %+v, %v", got, ok)
	}
	if added, err := store.Add(diagnose.Result{DeviceID: "pump-02", EventID: "boot-1-spectrum-0"}); !added || err != nil {
		t.Fatal("event ID should be scoped per device")
	}
}

func TestOpenStoreRestoresDiagnosisAndEventIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diagnoses.jsonl")
	first, err := diagnose.OpenStore(path, 10)
	if err != nil {
		t.Fatalf("open first: %v", err)
	}
	result := diagnose.Result{DeviceID: "motor-01", EventID: "boot-1-spectrum-0", Fault: "bearing_wear"}
	if added, err := first.Add(result); !added || err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}

	second, err := diagnose.OpenStore(path, 10)
	if err != nil {
		t.Fatalf("open second: %v", err)
	}
	defer second.Close()
	if second.Count() != 1 {
		t.Fatalf("restored count = %d, want 1", second.Count())
	}
	if added, err := second.Add(result); added || err != nil {
		t.Fatalf("restored event should deduplicate, added=%v err=%v", added, err)
	}
}

func TestClosedStoreRejectsWritesAndGetButKeepsSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diagnoses.jsonl")
	store, err := diagnose.OpenStore(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	result := diagnose.Result{DeviceID: "motor-01", EventID: "close-1", Fault: "normal"}
	if added, err := store.Add(result); err != nil || !added {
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
	if added, err := store.Add(result); added || !errors.Is(err, journal.ErrClosed) {
		t.Fatalf("add after close = %v, %v", added, err)
	}
	if _, ok := store.Get("motor-01", "close-1"); ok {
		t.Fatal("Get should reject access after store close")
	}
	if got := store.Count(); got != 1 {
		t.Fatalf("cached count = %d, want 1", got)
	}
}
