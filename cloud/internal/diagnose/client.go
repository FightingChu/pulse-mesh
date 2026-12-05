package diagnose

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"pulse-mesh/cloud/internal/jsoncheck"
)

var ErrCircuitOpen = errors.New("AI diagnosis circuit is open")

type Request struct {
	EventID      string    `json:"event_id,omitempty"`
	DeviceID     string    `json:"device_id"`
	Values       []float64 `json:"values"`
	SampleRateHz float64   `json:"sample_rate_hz"`
	RotationHz   float64   `json:"rotation_hz"`
}

type Result struct {
	EventID       string    `json:"event_id,omitempty"`
	DeviceID      string    `json:"device_id"`
	DominantHz    float64   `json:"dominant_hz"`
	PeakAmplitude float64   `json:"peak_amplitude"`
	LowBand       float64   `json:"low_band"`
	MidBand       float64   `json:"mid_band"`
	HighBand      float64   `json:"high_band"`
	Fault         string    `json:"fault"`
	DiagnosedAt   time.Time `json:"diagnosed_at"`
}

type Client struct {
	base             string
	hc               *http.Client
	mu               sync.Mutex
	failureThreshold int
	failureCount     int
	cooldown         time.Duration
	openUntil        time.Time
	probeInFlight    bool
	generation       uint64
}

type requestPermit struct {
	generation uint64
	probe      bool
}

func NewClient(base string) *Client {
	return NewClientWithBreaker(base, 10*time.Second, 3, 15*time.Second)
}

func NewClientWithBreaker(base string, timeout time.Duration, failureThreshold int, cooldown time.Duration) *Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if failureThreshold <= 0 {
		failureThreshold = 3
	}
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	return &Client{
		base:             strings.TrimRight(base, "/"),
		hc:               &http.Client{Timeout: timeout},
		failureThreshold: failureThreshold,
		cooldown:         cooldown,
	}
}

func (c *Client) Diagnose(ctx context.Context, req Request) (Result, error) {
	permit, err := c.beginRequest()
	if err != nil {
		return Result{}, err
	}
	result, countFailure, err := c.doDiagnose(ctx, req)
	if err == nil {
		c.finishRequest(permit, true, false)
	} else if callerErr := ctx.Err(); callerErr != nil && errors.Is(err, callerErr) {
		c.finishRequest(permit, false, false)
	} else {
		c.finishRequest(permit, false, countFailure)
	}
	return result, err
}

func (c *Client) beginRequest() (requestPermit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.openUntil.IsZero() {
		return requestPermit{generation: c.generation}, nil
	}
	if time.Now().Before(c.openUntil) {
		return requestPermit{}, ErrCircuitOpen
	}
	if c.probeInFlight {
		return requestPermit{}, ErrCircuitOpen
	}
	c.probeInFlight = true
	return requestPermit{generation: c.generation, probe: true}, nil
}

func (c *Client) finishRequest(permit requestPermit, succeeded, failed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if permit.generation != c.generation {
		return
	}
	if succeeded {
		if permit.probe {
			c.generation++
		}
		c.failureCount = 0
		c.openUntil = time.Time{}
		c.probeInFlight = false
		return
	}
	if !failed {
		if permit.probe {
			c.probeInFlight = false
		}
		return
	}
	c.failureCount++
	c.probeInFlight = false
	if permit.probe || c.failureCount >= c.failureThreshold {
		c.generation++
		c.openUntil = time.Now().Add(c.cooldown)
	}
}

func (c *Client) doDiagnose(ctx context.Context, req Request) (Result, bool, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Result{}, false, fmt.Errorf("marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/spectrum", bytes.NewReader(body))
	if err != nil {
		return Result{}, false, fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return Result{}, true, fmt.Errorf("call ai service: %w", err)
	}
	defer resp.Body.Close()

	const maxResponseBytes = 1 << 20
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return Result{}, true, fmt.Errorf("read ai response: %w", err)
	}
	if len(payload) > maxResponseBytes {
		return Result{}, true, fmt.Errorf("AI response exceeds 1 MiB limit")
	}
	if resp.StatusCode != http.StatusOK {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(payload, &apiErr) == nil && apiErr.Error != "" {
			return Result{}, resp.StatusCode >= http.StatusInternalServerError, fmt.Errorf("ai service: %s", apiErr.Error)
		}
		return Result{}, resp.StatusCode >= http.StatusInternalServerError, fmt.Errorf("ai service returned %d", resp.StatusCode)
	}

	if !utf8.Valid(payload) {
		return Result{}, true, fmt.Errorf("invalid AI response: body must be valid UTF-8")
	}
	if !jsoncheck.ValidSurrogatePairs(payload) {
		return Result{}, true, fmt.Errorf("invalid AI response: body contains an invalid Unicode escape or unpaired surrogate")
	}
	var decoded struct {
		Result
		DominantHz    *float64 `json:"dominant_hz"`
		PeakAmplitude *float64 `json:"peak_amplitude"`
		LowBand       *float64 `json:"low_band"`
		MidBand       *float64 `json:"mid_band"`
		HighBand      *float64 `json:"high_band"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return Result{}, true, fmt.Errorf("decode ai response: %w", err)
	}
	result := decoded.Result
	for _, feature := range []struct {
		name   string
		value  *float64
		target *float64
	}{
		{"dominant_hz", decoded.DominantHz, &result.DominantHz},
		{"peak_amplitude", decoded.PeakAmplitude, &result.PeakAmplitude},
		{"low_band", decoded.LowBand, &result.LowBand},
		{"mid_band", decoded.MidBand, &result.MidBand},
		{"high_band", decoded.HighBand, &result.HighBand},
	} {
		if feature.value == nil {
			return Result{}, true, fmt.Errorf("invalid AI response: %s is required and must be a number", feature.name)
		}
		*feature.target = *feature.value
	}
	if err := validateResult(req, result); err != nil {
		return Result{}, true, fmt.Errorf("invalid AI response: %w", err)
	}
	result.DiagnosedAt = time.Now().UTC()
	return result, false, nil
}

func validateResult(req Request, result Result) error {
	if result.DeviceID != req.DeviceID {
		return fmt.Errorf("device_id mismatch")
	}
	if result.EventID != req.EventID {
		return fmt.Errorf("event_id mismatch")
	}
	if result.Fault != "normal" && result.Fault != "bearing_wear" && result.Fault != "misalignment" && result.Fault != "imbalance" && result.Fault != "looseness" {
		return fmt.Errorf("unknown fault %q", result.Fault)
	}
	values := []float64{result.DominantHz, result.PeakAmplitude, result.LowBand, result.MidBand, result.HighBand}
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return fmt.Errorf("non-finite feature")
		}
	}
	if result.DominantHz < 0 || result.PeakAmplitude < 0 || result.LowBand < 0 || result.MidBand < 0 || result.HighBand < 0 {
		return fmt.Errorf("negative spectrum feature")
	}
	// AI reports frequency to two decimal places, including the Nyquist bin.
	if req.SampleRateHz > 0 && result.DominantHz > req.SampleRateHz/2+0.005 {
		return fmt.Errorf("dominant_hz exceeds the sampling Nyquist limit")
	}
	if result.LowBand > 1 || result.MidBand > 1 || result.HighBand > 1 {
		return fmt.Errorf("band energy ratios must be between 0 and 1")
	}
	bandTotal := result.LowBand + result.MidBand + result.HighBand
	if bandTotal > 1.05 {
		return fmt.Errorf("band energy ratios sum to %.4f", bandTotal)
	}
	return nil
}
