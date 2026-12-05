package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/ingest"
	"pulse-mesh/cloud/internal/journal"
)

const maxJSONBody = 128 * 1024
const maxWaveformValues = 1024
const maxConcurrentDiagnoses = 4
const maxSampleBatch = 100

func New(store *ingest.Store, engine *alerts.Engine, ai *diagnose.Client, diagnoses *diagnose.Store) http.Handler {
	metrics := NewMetrics()
	mux := http.NewServeMux()
	diagnoseSlots := make(chan struct{}, maxConcurrentDiagnoses)
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		sampleCount, sampleBytes, sampleFailures := store.Stats()
		diagnosisCount, diagnosisBytes, diagnosisFailures := diagnoses.Stats()
		alertCount, alertBytes, alertFailures := engine.Stats()
		metrics.setStore("samples", sampleCount, sampleBytes, sampleFailures)
		metrics.setStore("diagnoses", diagnosisCount, diagnosisBytes, diagnosisFailures)
		metrics.setStore("alerts", alertCount, alertBytes, alertFailures)
		metrics.Handler().ServeHTTP(w, r)
	})

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/health/live", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		checks := map[string]error{
			"samples":   store.Check(),
			"diagnoses": diagnoses.Check(),
			"alerts":    engine.Check(),
		}
		for name, err := range checks {
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "store": name})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})

	mux.HandleFunc("/api/v1/samples", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			var input sampleInput
			if err := decodeJSON(w, r, &input); err != nil {
				writeDecodeError(w, err)
				return
			}
			s := input.Sample
			if err := validateSample(s); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			added, created, err := processSample(store, engine, s)
			if err != nil {
				writeStorageError(w, err, "sample persistence failed")
				return
			}
			if !added {
				writeJSON(w, http.StatusOK, map[string]any{
					"stored":    store.Count(),
					"duplicate": true,
					"alert":     created,
				})
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{
				"stored": store.Count(),
				"alert":  created,
			})
		case http.MethodGet:
			query, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid query encoding"})
				return
			}
			if err := validateSingleQueryValue(query, "device"); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			limit, err := queryLimit(query, 100)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, store.List(query.Get("device"), limit))
		default:
			w.Header().Set("Allow", "GET, POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	})

	mux.HandleFunc("/api/v1/samples/batch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var inputs []sampleInput
		if err := decodeJSON(w, r, &inputs); err != nil {
			writeDecodeError(w, err)
			return
		}
		if len(inputs) == 0 || len(inputs) > maxSampleBatch {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "batch must contain between 1 and 100 samples"})
			return
		}
		samples := make([]ingest.Sample, len(inputs))
		for index, input := range inputs {
			if err := validateSample(input.Sample); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "index": index})
				return
			}
			samples[index] = input.Sample
		}
		addedItems, batchAlerts, err := processSamples(store, engine, samples)
		if err != nil {
			writeStorageError(w, err, "batch persistence failed")
			return
		}
		stored := 0
		duplicates := 0
		for _, added := range addedItems {
			if added {
				stored++
			} else {
				duplicates++
			}
		}
		status := http.StatusCreated
		if stored == 0 {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{
			"received":   len(samples),
			"stored":     stored,
			"duplicates": duplicates,
			"alerts":     batchAlerts,
		})
	})

	mux.HandleFunc("/api/v1/alerts", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid query encoding"})
			return
		}
		for _, name := range []string{"device", "include_acked"} {
			if err := validateSingleQueryValue(query, name); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
		includeAcked := query.Get("include_acked") == "1"
		writeJSON(w, http.StatusOK, engine.List(query.Get("device"), includeAcked))
	})

	mux.HandleFunc("/api/v1/alerts/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/alerts/"), "/ack")
		if id == "" || !strings.HasSuffix(r.URL.Path, "/ack") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "use POST /api/v1/alerts/{id}/ack"})
			return
		}
		acked, err := engine.AckWithError(id)
		if err != nil {
			writeStorageError(w, err, "alert persistence failed")
			return
		}
		if !acked {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "acked", "id": id})
	})

	mux.HandleFunc("/api/v1/diagnose", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var input diagnosisInput
		if err := decodeJSON(w, r, &input); err != nil {
			writeDecodeError(w, err)
			return
		}
		req := input.Request
		if req.DeviceID == "" || len(req.Values) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device_id and values are required"})
			return
		}
		if len(req.DeviceID) > 64 || len(req.EventID) > 128 || strings.ContainsAny(req.DeviceID+req.EventID, "\r\n\x00") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "device_id and event_id exceed limits or contain control characters"})
			return
		}
		if len(req.Values) != maxWaveformValues {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "values must contain exactly 1024 samples"})
			return
		}
		if !finite(req.SampleRateHz) || !finite(req.RotationHz) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sample_rate_hz or rotation_hz"})
			return
		}
		if req.SampleRateHz == 0 {
			req.SampleRateHz = 1000
		}
		if req.SampleRateHz < 240 || req.RotationHz < 0 || req.SampleRateHz < 2*req.RotationHz {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sample_rate_hz must be at least 240 and satisfy the rotation Nyquist limit"})
			return
		}
		for _, value := range req.Values {
			if !finite(value) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "waveform values must be finite numbers"})
				return
			}
		}
		if err := diagnoses.Check(); err != nil {
			writeStorageError(w, err, "diagnosis storage unavailable")
			return
		}
		if req.EventID != "" {
			if previous, ok := diagnoses.Get(req.DeviceID, req.EventID); ok {
				alert, err := engine.EvaluateFaultEventWithError(previous.DeviceID, previous.EventID, previous.Fault)
				if err != nil {
					writeStorageError(w, err, "alert persistence failed")
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"diagnosis": previous,
					"alert":     alert,
					"duplicate": true,
				})
				return
			}
		}
		select {
		case diagnoseSlots <- struct{}{}:
			defer func() { <-diagnoseSlots }()
		default:
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "diagnosis capacity reached"})
			return
		}

		result, err := ai.Diagnose(r.Context(), req)
		if err != nil {
			if errors.Is(err, diagnose.ErrCircuitOpen) {
				w.Header().Set("Retry-After", "15")
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		added, err := diagnoses.Add(result)
		if err != nil {
			writeStorageError(w, err, "diagnosis persistence failed")
			return
		}
		if !added {
			if previous, ok := diagnoses.Get(req.DeviceID, req.EventID); ok {
				alert, err := engine.EvaluateFaultEventWithError(previous.DeviceID, previous.EventID, previous.Fault)
				if err != nil {
					writeStorageError(w, err, "alert persistence failed")
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"diagnosis": previous,
					"alert":     alert,
					"duplicate": true,
				})
				return
			}
		}
		alert, err := engine.EvaluateFaultEventWithError(result.DeviceID, result.EventID, result.Fault)
		if err != nil {
			writeStorageError(w, err, "alert persistence failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"diagnosis": result,
			"alert":     alert,
		})
	})

	mux.HandleFunc("/api/v1/diagnoses", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid query encoding"})
			return
		}
		if err := validateSingleQueryValue(query, "device"); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		limit, err := queryLimit(query, 100)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, diagnoses.List(query.Get("device"), limit))
	})

	return withLogging(metrics, withCORS(withRecovery(mux)))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeStorageError(w http.ResponseWriter, err error, message string) {
	status := http.StatusInternalServerError
	if errors.Is(err, journal.ErrCapacity) {
		status = http.StatusInsufficientStorage
	} else if errors.Is(err, journal.ErrClosed) {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if !utf8.Valid(body) {
		return errors.New("request body must be valid UTF-8")
	}
	if !validSurrogatePairs(body) {
		return errors.New("request body contains an invalid Unicode escape or unpaired surrogate")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("request must contain a single JSON value")
		}
		return err
	}
	return nil
}

func validSurrogatePairs(body []byte) bool {
	// encoding/json otherwise replaces lone UTF-16 surrogates with U+FFFD.
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			continue
		}
		i++
		if i >= len(body) || body[i] != 'u' {
			continue
		}
		if i+4 >= len(body) {
			return false
		}
		code, err := strconv.ParseUint(string(body[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code > 0xdbff || i+6 >= len(body) || body[i+1] != '\\' || body[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(body[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

func writeDecodeError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func validateSample(s ingest.Sample) error {
	if s.DeviceID == "" || s.Metric == "" {
		return errors.New("device_id and metric are required")
	}
	if len(s.DeviceID) > 64 || len(s.Metric) > 64 || len(s.EventID) > 128 {
		return errors.New("device_id and metric must be at most 64 characters; event_id must be at most 128 characters")
	}
	if strings.ContainsAny(s.DeviceID+s.Metric+s.EventID, "\r\n\x00") {
		return errors.New("sample identifiers must not contain control characters")
	}
	if !finite(s.Value) || !finite(s.TempC) || (s.Level != "" && s.Level != "normal" && s.Level != "warning" && s.Level != "critical") {
		return errors.New("invalid sample values or level")
	}
	if _, err := s.Ts.MarshalJSON(); err != nil {
		return errors.New("ts must be representable as an RFC 3339 timestamp")
	}
	return nil
}

func processSample(store *ingest.Store, engine *alerts.Engine, sample ingest.Sample) (bool, *alerts.Alert, error) {
	addedItems, createdAlerts, err := processSamples(store, engine, []ingest.Sample{sample})
	if err != nil {
		return false, nil, err
	}
	if len(createdAlerts) == 0 {
		return addedItems[0], nil, nil
	}
	return addedItems[0], &createdAlerts[0], nil
}

func processSamples(store *ingest.Store, engine *alerts.Engine, samples []ingest.Sample) ([]bool, []alerts.Alert, error) {
	added, stored, err := store.AddBatchWithSamples(samples)
	if err != nil {
		return nil, nil, err
	}
	created, err := engine.EvaluateBatchWithError(stored)
	if err != nil {
		return added, nil, err
	}
	return added, created, nil
}

func queryLimit(query url.Values, defaultLimit int) (int, error) {
	values, exists := query["limit"]
	if !exists {
		return defaultLimit, nil
	}
	if len(values) != 1 || values[0] == "" {
		return 0, errors.New("limit must be provided once as an integer between 1 and 100")
	}
	limit, err := strconv.Atoi(values[0])
	if err != nil || limit < 1 || limit > 100 {
		return 0, errors.New("limit must be an integer between 1 and 100")
	}
	return limit, nil
}

func validateSingleQueryValue(query url.Values, name string) error {
	if values, exists := query[name]; exists && len(values) != 1 {
		return fmt.Errorf("%s must be provided at most once", name)
	}
	return nil
}
