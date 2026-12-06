package alerts

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"pulse-mesh/cloud/internal/ingest"
	"pulse-mesh/cloud/internal/journal"
	"pulse-mesh/cloud/internal/jsoncheck"
)

type Alert struct {
	ID        string     `json:"id"`
	EventID   string     `json:"event_id,omitempty"`
	DeviceID  string     `json:"device_id"`
	Metric    string     `json:"metric"`
	Level     string     `json:"level"`
	Value     float64    `json:"value"`
	Message   string     `json:"message"`
	CreatedAt time.Time  `json:"created_at"`
	Acked     bool       `json:"acked"`
	AckedAt   *time.Time `json:"acked_at,omitempty"`
}

type Engine struct {
	mu           sync.Mutex
	items        []Alert
	seen         map[windowKey]time.Time
	eventSeen    map[[sha256.Size]byte]struct{}
	window       time.Duration
	seq          int
	maxKeep      int
	file         *os.File
	writesFailed uint64
	closed       bool
}

type windowKey struct {
	deviceID string
	metric   string
	level    string
}

func New(window time.Duration) *Engine {
	if window <= 0 {
		window = 5 * time.Minute
	}
	return &Engine{
		seen:      make(map[windowKey]time.Time),
		eventSeen: make(map[[sha256.Size]byte]struct{}),
		window:    window,
		maxKeep:   1000,
	}
}

type journalRecord struct {
	Type     string     `json:"type"`
	Alert    *Alert     `json:"alert,omitempty"`
	ID       string     `json:"id,omitempty"`
	SeenKey  string     `json:"seen_key,omitempty"`
	EventKey string     `json:"event_key,omitempty"`
	SeenAt   *time.Time `json:"seen_at,omitempty"`
}

func OpenStore(path string, window time.Duration) (*Engine, error) {
	if path == "" {
		return New(window), nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, fmt.Errorf("create alert store directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open alert store: %w", err)
	}
	if _, err := journal.RepairIncompleteTail(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("repair alert store: %w", err)
	}
	engine := New(window)
	engine.file = file
	if err := engine.load(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return engine, nil
}

func (e *Engine) load(file *os.File) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek alert store: %w", err)
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024+1) // Include the record's newline.
	line := 0
	for scanner.Scan() {
		line++
		if len(scanner.Bytes()) == 0 {
			continue
		}
		if !utf8.Valid(scanner.Bytes()) {
			return fmt.Errorf("decode alert store line %d: record must be valid UTF-8", line)
		}
		if !jsoncheck.ValidSurrogatePairs(scanner.Bytes()) {
			return fmt.Errorf("decode alert store line %d: record contains an invalid Unicode escape or unpaired surrogate", line)
		}
		var record journalRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return fmt.Errorf("decode alert store line %d: %w", line, err)
		}
		switch record.Type {
		case "create":
			if record.Alert == nil {
				return fmt.Errorf("decode alert store line %d: alert create record has no alert", line)
			}
			if record.SeenKey != "" && record.SeenAt != nil {
				key := windowKey{record.Alert.DeviceID, record.Alert.Metric, record.Alert.Level}
				e.seen[key] = *record.SeenAt
			}
			if record.EventKey != "" {
				e.eventSeen[decodeEventKey(record.EventKey)] = struct{}{}
			}
			e.addMemory(*record.Alert)
		case "ack":
			e.ackMemory(record.ID, record.AckedAt())
		case "dedup":
			if record.EventKey == "" {
				return fmt.Errorf("decode alert store line %d: dedup record has no event key", line)
			}
			e.eventSeen[decodeEventKey(record.EventKey)] = struct{}{}
		default:
			return fmt.Errorf("decode alert store line %d: unknown alert journal record %q", line, record.Type)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read alert store line %d: %w", line+1, err)
	}
	_, err := file.Seek(0, io.SeekEnd)
	return err
}

func (r journalRecord) AckedAt() time.Time {
	if r.SeenAt != nil {
		return *r.SeenAt
	}
	return time.Now().UTC()
}

func (e *Engine) addMemory(alert Alert) {
	e.items = append(e.items, alert)
	if number, err := strconv.Atoi(strings.TrimPrefix(alert.ID, "alert-")); err == nil && number > e.seq {
		e.seq = number
	}
	if len(e.items) > e.maxKeep {
		removed := e.items[0]
		key := windowKey{removed.DeviceID, removed.Metric, removed.Level}
		if seenAt, ok := e.seen[key]; ok && seenAt.Equal(removed.CreatedAt) {
			delete(e.seen, key)
		}
		e.items = e.items[len(e.items)-e.maxKeep:]
	}
}

func (e *Engine) appendRecord(record journalRecord) error {
	if e.file == nil {
		return nil
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode alert record: %w", err)
	}
	if err := journal.AppendSyncedLimit(e.file, append(encoded, '\n'), journal.MaxJournalBytes); err != nil {
		if !errors.Is(err, journal.ErrCapacity) {
			e.writesFailed++
		}
		return fmt.Errorf("persist alert record: %w", err)
	}
	return nil
}

func (e *Engine) Evaluate(s ingest.Sample) *Alert {
	alert, _ := e.EvaluateWithError(s)
	return alert
}

func (e *Engine) EvaluateWithError(s ingest.Sample) (*Alert, error) {
	alerts, err := e.EvaluateBatchWithError([]ingest.Sample{s})
	if err != nil || len(alerts) == 0 {
		return nil, err
	}
	return &alerts[0], nil
}

func (e *Engine) EvaluateBatchWithError(samples []ingest.Sample) ([]Alert, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, journal.ErrClosed
	}
	if len(samples) == 0 {
		return []Alert{}, nil
	}

	now := time.Now().UTC()
	seenEvents := make(map[[sha256.Size]byte]struct{}, len(samples))
	seenWindow := make(map[windowKey]time.Time)
	newEvents := make(map[[sha256.Size]byte]struct{})
	records := make([]journalRecord, 0, len(samples))
	alerts := make([]Alert, 0, len(samples))
	for _, sample := range samples {
		if sample.Level != "warning" && sample.Level != "critical" {
			continue
		}
		metric := sample.Metric
		message := fmt.Sprintf("%s on %s is %s (%.2f)", metric, sample.DeviceID, sample.Level, sample.Value)
		if err := e.planAlert(sample.EventID, sample.DeviceID, metric, sample.Level, sample.Value, message, now, seenEvents, seenWindow, newEvents, &records, &alerts); err != nil {
			return nil, err
		}
	}
	if err := e.appendRecords(records); err != nil {
		return nil, err
	}
	e.commitPlanned(records, seenWindow, newEvents)
	return alerts, nil
}

func (e *Engine) EvaluateFaultEventBatchWithError(deviceID string, events []FaultEvent) ([]Alert, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, journal.ErrClosed
	}
	if len(events) == 0 {
		return []Alert{}, nil
	}

	now := time.Now().UTC()
	seenEvents := make(map[[sha256.Size]byte]struct{}, len(events))
	seenWindow := make(map[windowKey]time.Time)
	newEvents := make(map[[sha256.Size]byte]struct{})
	records := make([]journalRecord, 0, len(events))
	alerts := make([]Alert, 0, len(events))
	for _, event := range events {
		level := FaultLevel(event.Fault)
		if level == "" {
			continue
		}
		message := fmt.Sprintf("%s detected on %s", event.Fault, deviceID)
		if err := e.planAlert(event.EventID, deviceID, "fault:"+event.Fault, level, 0, message, now, seenEvents, seenWindow, newEvents, &records, &alerts); err != nil {
			return nil, err
		}
	}
	if err := e.appendRecords(records); err != nil {
		return nil, err
	}
	e.commitPlanned(records, seenWindow, newEvents)
	return alerts, nil
}

type FaultEvent struct {
	EventID string
	Fault   string
}

func hashEventKey(deviceID, eventID string) string {
	key := hashEventKeyBytes(deviceID, eventID)
	if eventID == "" {
		return ""
	}
	return hex.EncodeToString(key[:])
}

func hashEventKeyBytes(deviceID, eventID string) [sha256.Size]byte {
	if eventID == "" {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(deviceID + "\x00" + eventID))
}

func EventDedupKey(deviceID, eventID string) string {
	return hashEventKey(deviceID, eventID)
}

func decodeEventKey(key string) [sha256.Size]byte {
	if strings.ContainsRune(key, '\x00') {
		return sha256.Sum256([]byte(key))
	}
	decoded, err := hex.DecodeString(key)
	if err == nil && len(decoded) == sha256.Size {
		var result [sha256.Size]byte
		copy(result[:], decoded)
		return result
	}
	return sha256.Sum256([]byte(key))
}

func (e *Engine) planAlert(eventID, deviceID, metric, level string, value float64, message string, now time.Time,
	seenEvents map[[sha256.Size]byte]struct{}, seenWindow map[windowKey]time.Time,
	newEvents map[[sha256.Size]byte]struct{},
	records *[]journalRecord, alerts *[]Alert) error {
	key := windowKey{deviceID, metric, level}
	eventKey := ""
	var eventKeyBytes [sha256.Size]byte
	if eventID != "" {
		eventKeyBytes = hashEventKeyBytes(deviceID, eventID)
		eventKey = hex.EncodeToString(eventKeyBytes[:])
		if _, exists := e.eventSeen[eventKeyBytes]; exists {
			return nil
		}
		if _, exists := seenEvents[eventKeyBytes]; exists {
			return nil
		}
	}
	seenAt, exists := seenWindow[key]
	if !exists {
		seenAt, exists = e.seen[key]
	}
	if exists && now.Sub(seenAt) < e.window {
		if eventID != "" {
			*records = append(*records, journalRecord{Type: "dedup", EventKey: eventKey})
			seenEvents[eventKeyBytes] = struct{}{}
			newEvents[eventKeyBytes] = struct{}{}
		}
		return nil
	}

	alert := Alert{
		ID:        fmt.Sprintf("alert-%d", e.seq+len(*alerts)+1),
		EventID:   eventID,
		DeviceID:  deviceID,
		Metric:    metric,
		Level:     level,
		Value:     value,
		Message:   message,
		CreatedAt: now,
	}
	*records = append(*records, journalRecord{Type: "create", Alert: &alert, SeenKey: deviceID + "|" + metric + "|" + level, EventKey: eventKey, SeenAt: &now})
	seenWindow[key] = now
	if eventID != "" {
		seenEvents[eventKeyBytes] = struct{}{}
		newEvents[eventKeyBytes] = struct{}{}
	}
	*alerts = append(*alerts, alert)
	return nil
}

func (e *Engine) appendRecords(records []journalRecord) error {
	if len(records) == 0 || e.file == nil {
		return nil
	}
	var payload []byte
	for _, record := range records {
		encoded, err := json.Marshal(record)
		if err != nil {
			return fmt.Errorf("encode alert record: %w", err)
		}
		payload = append(payload, encoded...)
		payload = append(payload, '\n')
	}
	if err := journal.AppendSyncedLimit(e.file, payload, journal.MaxJournalBytes); err != nil {
		if !errors.Is(err, journal.ErrCapacity) {
			e.writesFailed++
		}
		return fmt.Errorf("persist alert batch: %w", err)
	}
	return nil
}

func (e *Engine) commitPlanned(records []journalRecord, seenWindow map[windowKey]time.Time, newEvents map[[sha256.Size]byte]struct{}) {
	for key, at := range seenWindow {
		e.seen[key] = at
	}
	for key := range newEvents {
		e.eventSeen[key] = struct{}{}
	}
	for _, record := range records {
		if record.Type == "create" && record.Alert != nil {
			e.seq++
			e.addMemory(*record.Alert)
		}
	}
}

func FaultLevel(fault string) string {
	switch fault {
	case "bearing_wear", "misalignment":
		return "critical"
	case "imbalance", "looseness":
		return "warning"
	default:
		return ""
	}
}

func (e *Engine) EvaluateFault(deviceID, fault string) *Alert {
	alert, _ := e.EvaluateFaultWithError(deviceID, fault)
	return alert
}

func (e *Engine) EvaluateFaultWithError(deviceID, fault string) (*Alert, error) {
	return e.EvaluateFaultEventWithError(deviceID, "", fault)
}

func (e *Engine) EvaluateFaultEventWithError(deviceID, eventID, fault string) (*Alert, error) {
	level := FaultLevel(fault)
	message := fmt.Sprintf("%s detected on %s", fault, deviceID)
	return e.raise(eventID, deviceID, "fault:"+fault, level, 0, message)
}

func (e *Engine) raise(eventID, deviceID, metric, level string, value float64, message string) (*Alert, error) {
	key := windowKey{deviceID, metric, level}
	var eventKey [sha256.Size]byte
	eventKeyString := ""
	if eventID != "" {
		eventKey = hashEventKeyBytes(deviceID, eventID)
		eventKeyString = hex.EncodeToString(eventKey[:])
	}
	now := time.Now().UTC()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, journal.ErrClosed
	}
	if level == "" {
		return nil, nil
	}
	if eventID != "" {
		if _, exists := e.eventSeen[eventKey]; exists {
			return nil, nil
		}
	}

	if last, ok := e.seen[key]; ok && now.Sub(last) < e.window {
		if eventID != "" {
			if err := e.appendRecord(journalRecord{Type: "dedup", EventKey: eventKeyString}); err != nil {
				return nil, err
			}
			e.eventSeen[eventKey] = struct{}{}
		}
		return nil, nil
	}

	alert := Alert{
		ID:        fmt.Sprintf("alert-%d", e.seq+1),
		EventID:   eventID,
		DeviceID:  deviceID,
		Metric:    metric,
		Level:     level,
		Value:     value,
		Message:   message,
		CreatedAt: now,
	}
	if err := e.appendRecord(journalRecord{Type: "create", Alert: &alert, SeenKey: deviceID + "|" + metric + "|" + level, EventKey: eventKeyString, SeenAt: &now}); err != nil {
		return nil, err
	}
	e.seq++
	e.seen[key] = now
	if eventID != "" {
		e.eventSeen[eventKey] = struct{}{}
	}
	e.addMemory(alert)
	return &alert, nil
}

func (e *Engine) List(device string, includeAcked bool) []Alert {
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]Alert, 0, len(e.items))
	for _, a := range e.items {
		if device != "" && a.DeviceID != device {
			continue
		}
		if !includeAcked && a.Acked {
			continue
		}
		if a.AckedAt != nil {
			ackedAt := *a.AckedAt
			a.AckedAt = &ackedAt
		}
		out = append(out, a)
	}
	return out
}

func (e *Engine) Ack(id string) bool {
	acked, _ := e.AckWithError(id)
	return acked
}

func (e *Engine) AckWithError(id string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return false, journal.ErrClosed
	}

	for i := range e.items {
		if e.items[i].ID != id {
			continue
		}
		if e.items[i].Acked {
			return true, nil
		}
		now := time.Now().UTC()
		if err := e.appendRecord(journalRecord{Type: "ack", ID: id, SeenAt: &now}); err != nil {
			return false, err
		}
		e.items[i].Acked = true
		e.items[i].AckedAt = &now
		return true, nil
	}
	return false, nil
}

func (e *Engine) ackMemory(id string, at time.Time) {
	for i := range e.items {
		if e.items[i].ID == id {
			e.items[i].Acked = true
			e.items[i].AckedAt = &at
			return
		}
	}
}

func (e *Engine) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.file == nil {
		e.closed = true
		return nil
	}
	err := e.file.Close()
	e.closed = true
	return err
}

func (e *Engine) Check() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return journal.ErrClosed
	}
	if e.file == nil {
		return nil
	}
	if _, err := e.file.Stat(); err != nil {
		return err
	}
	return e.file.Sync()
}

func (e *Engine) Stats() (int, int64, uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var bytes int64
	if e.file != nil {
		if info, err := e.file.Stat(); err == nil {
			bytes = info.Size()
		}
	}
	return len(e.items), bytes, e.writesFailed
}
