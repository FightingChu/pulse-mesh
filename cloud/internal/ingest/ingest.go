package ingest

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"pulse-mesh/cloud/internal/journal"
	"pulse-mesh/cloud/internal/jsoncheck"
)

type Sample struct {
	EventID  string    `json:"event_id,omitempty"`
	DeviceID string    `json:"device_id"`
	Metric   string    `json:"metric"`
	Value    float64   `json:"value"`
	Level    string    `json:"level,omitempty"`
	TempC    float64   `json:"temp_c,omitempty"`
	Ts       time.Time `json:"ts"`
}

type Store struct {
	mu           sync.Mutex
	items        []Sample
	positions    map[[sha256.Size]byte]uint64
	firstPos     uint64
	file         *os.File
	writesFailed uint64
	closed       bool
}

func NewStore() *Store { return &Store{positions: make(map[[sha256.Size]byte]uint64)} }

func OpenStore(path string) (*Store, error) {
	if path == "" {
		return NewStore(), nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, fmt.Errorf("create sample store directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open sample store: %w", err)
	}
	if _, err := journal.RepairIncompleteTail(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("repair sample store: %w", err)
	}
	store := NewStore()
	store.file = file
	if err := store.load(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) load(file *os.File) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek sample store: %w", err)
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
			return fmt.Errorf("decode sample store line %d: record must be valid UTF-8", line)
		}
		if !jsoncheck.ValidSurrogatePairs(scanner.Bytes()) {
			return fmt.Errorf("decode sample store line %d: record contains an invalid Unicode escape or unpaired surrogate", line)
		}
		var sample *Sample
		if err := json.Unmarshal(scanner.Bytes(), &sample); err != nil {
			return fmt.Errorf("decode sample store line %d: %w", line, err)
		}
		if sample == nil {
			return fmt.Errorf("decode sample store line %d: record must not be null", line)
		}
		s.addMemory(*sample)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read sample store line %d: %w", line+1, err)
	}
	_, err := file.Seek(0, io.SeekEnd)
	return err
}

func (s *Store) addMemory(v Sample) bool {
	key := eventKey(v.DeviceID, v.EventID)
	if v.EventID != "" {
		if _, exists := s.positions[key]; exists {
			return false
		}
		s.positions[key] = s.firstPos + uint64(len(s.items))
	}
	s.items = append(s.items, v)
	if len(s.items) > 10000 {
		removed := s.items[0]
		if removed.EventID != "" {
			removedKey := eventKey(removed.DeviceID, removed.EventID)
			delete(s.positions, removedKey)
		}
		s.items = s.items[len(s.items)-10000:]
		s.firstPos++
	}
	return true
}

func (s *Store) Add(v Sample) (bool, error) {
	added, err := s.AddBatch([]Sample{v})
	if err != nil {
		return false, err
	}
	return added[0], nil
}

func (s *Store) AddBatch(samples []Sample) ([]bool, error) {
	added, _, err := s.AddBatchWithSamples(samples)
	return added, err
}

func (s *Store) AddBatchWithSamples(samples []Sample) ([]bool, []Sample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, journal.ErrClosed
	}
	if len(samples) == 0 {
		return []bool{}, []Sample{}, nil
	}
	prepared := append([]Sample(nil), samples...)
	for i := range prepared {
		if prepared[i].Ts.IsZero() {
			prepared[i].Ts = time.Now().UTC()
		}
	}

	added := make([]bool, len(prepared))
	batchSeen := make(map[[sha256.Size]byte]int, len(prepared))
	encoded := make([][]byte, 0, len(prepared))
	for i, sample := range prepared {
		key := eventKey(sample.DeviceID, sample.EventID)
		if sample.EventID != "" {
			if position, exists := s.positions[key]; exists {
				prepared[i] = s.items[position-s.firstPos]
				continue
			}
			if first, exists := batchSeen[key]; exists {
				prepared[i] = prepared[first]
				continue
			}
			batchSeen[key] = i
		}
		added[i] = true
		if s.file != nil {
			line, err := json.Marshal(sample)
			if err != nil {
				return nil, nil, fmt.Errorf("encode sample %d: %w", i, err)
			}
			encoded = append(encoded, append(line, '\n'))
		}
	}

	if s.file != nil && len(encoded) > 0 {
		var record []byte
		for _, line := range encoded {
			record = append(record, line...)
		}
		if err := journal.AppendSyncedLimit(s.file, record, journal.MaxJournalBytes); err != nil {
			if !errors.Is(err, journal.ErrCapacity) {
				s.writesFailed++
			}
			return nil, nil, fmt.Errorf("persist sample batch: %w", err)
		}
	}
	for i, sample := range prepared {
		if added[i] {
			s.addMemory(sample)
		}
	}
	return added, prepared, nil
}

func eventKey(deviceID, eventID string) [sha256.Size]byte {
	if eventID == "" {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(deviceID + "\x00" + eventID))
}

func (s *Store) Stats() (int, int64, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bytes int64
	if s.file != nil {
		if info, err := s.file.Stat(); err == nil {
			bytes = info.Size()
		}
	}
	return len(s.items), bytes, s.writesFailed
}

func (s *Store) List(device string, n int) []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Sample, 0)
	for i := len(s.items) - 1; i >= 0 && len(out) < n; i-- {
		if device == "" || s.items[i].DeviceID == device {
			out = append(out, s.items[i])
		}
	}
	return out
}

func (s *Store) Count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.items) }

func (s *Store) Check() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return journal.ErrClosed
	}
	if s.file == nil {
		return nil
	}
	if _, err := s.file.Stat(); err != nil {
		return err
	}
	return s.file.Sync()
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.file == nil {
		s.closed = true
		return nil
	}
	err := s.file.Close()
	s.closed = true
	return err
}
