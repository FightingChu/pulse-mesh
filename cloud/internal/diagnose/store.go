package diagnose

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
	"unicode/utf8"

	"pulse-mesh/cloud/internal/journal"
	"pulse-mesh/cloud/internal/jsoncheck"
)

type Store struct {
	mu           sync.Mutex
	items        []Result
	limit        int
	positions    map[[sha256.Size]byte]uint64
	firstPos     uint64
	file         *os.File
	writesFailed uint64
	closed       bool
}

func NewStore(limit int) *Store {
	if limit <= 0 {
		limit = 1000
	}
	return &Store{limit: limit, positions: make(map[[sha256.Size]byte]uint64)}
}

func OpenStore(path string, limit int) (*Store, error) {
	if path == "" {
		return NewStore(limit), nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, fmt.Errorf("create diagnosis store directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open diagnosis store: %w", err)
	}
	if _, err := journal.RepairIncompleteTail(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("repair diagnosis store: %w", err)
	}
	store := NewStore(limit)
	store.file = file
	if err := store.load(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) load(file *os.File) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek diagnosis store: %w", err)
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
			return fmt.Errorf("decode diagnosis store line %d: record must be valid UTF-8", line)
		}
		if !jsoncheck.ValidSurrogatePairs(scanner.Bytes()) {
			return fmt.Errorf("decode diagnosis store line %d: record contains an invalid Unicode escape or unpaired surrogate", line)
		}
		var result *Result
		if err := json.Unmarshal(scanner.Bytes(), &result); err != nil {
			return fmt.Errorf("decode diagnosis store line %d: %w", line, err)
		}
		if result == nil {
			return fmt.Errorf("decode diagnosis store line %d: record must not be null", line)
		}
		s.addMemory(*result)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read diagnosis store line %d: %w", line+1, err)
	}
	_, err := file.Seek(0, io.SeekEnd)
	return err
}

func (s *Store) addMemory(r Result) bool {
	key := resultKey(r.DeviceID, r.EventID)
	if r.EventID != "" {
		if _, exists := s.positions[key]; exists {
			return false
		}
		s.positions[key] = s.firstPos + uint64(len(s.items))
	}
	s.items = append(s.items, r)
	if len(s.items) > s.limit {
		removed := s.items[0]
		if removed.EventID != "" {
			removedKey := resultKey(removed.DeviceID, removed.EventID)
			delete(s.positions, removedKey)
		}
		s.items = s.items[len(s.items)-s.limit:]
		s.firstPos++
	}
	return true
}

func (s *Store) Add(r Result) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, journal.ErrClosed
	}
	key := resultKey(r.DeviceID, r.EventID)
	if r.EventID != "" {
		if _, exists := s.positions[key]; exists {
			return false, nil
		}
	}
	if s.file != nil {
		encoded, err := json.Marshal(r)
		if err != nil {
			return false, fmt.Errorf("encode diagnosis: %w", err)
		}
		if err := journal.AppendSyncedLimit(s.file, append(encoded, '\n'), journal.MaxJournalBytes); err != nil {
			if !errors.Is(err, journal.ErrCapacity) {
				s.writesFailed++
			}
			return false, fmt.Errorf("persist diagnosis: %w", err)
		}
	}
	return s.addMemory(r), nil
}

func (s *Store) Get(device, eventID string) (Result, bool) {
	if eventID == "" {
		return Result{}, false
	}
	key := resultKey(device, eventID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Result{}, false
	}
	position, retained := s.positions[key]
	if !retained {
		return Result{}, false
	}
	return s.items[position-s.firstPos], true
}

func resultKey(deviceID, eventID string) [sha256.Size]byte {
	if eventID == "" {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(deviceID + "\x00" + eventID))
}

func (s *Store) List(device string, limit int) []Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	out := make([]Result, 0, limit)
	for i := len(s.items) - 1; i >= 0 && len(out) < limit; i-- {
		if device == "" || s.items[i].DeviceID == device {
			out = append(out, s.items[i])
		}
	}
	return out
}

func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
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
