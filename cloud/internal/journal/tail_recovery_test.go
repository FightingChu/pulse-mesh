package journal_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pulse-mesh/cloud/internal/journal"
)

func TestRepairRejectsOversizedTailWithoutChangingFile(t *testing.T) {
	const limit = 2 * 1024 * 1024
	for _, complete := range []bool{false, true} {
		for _, prefix := range []string{"", "{\"event_id\":\"saved\"}\n"} {
			t.Run(fmt.Sprintf("complete=%v/prefix=%v", complete, prefix != ""), func(t *testing.T) {
				tail := `{"payload":"` + strings.Repeat("x", limit)
				if complete {
					tail += `"}`
				}
				original := []byte(prefix + tail)
				path := filepath.Join(t.TempDir(), "oversized.jsonl")
				if err := os.WriteFile(path, original, 0600); err != nil {
					t.Fatal(err)
				}
				file, err := os.OpenFile(path, os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				repaired, repairErr := journal.RepairIncompleteTail(file)
				if repairErr == nil || repaired {
					t.Errorf("oversized tail repair = %v, %v; want rejection without repair", repaired, repairErr)
				}
				content, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(content, original) {
					t.Errorf("oversized tail changed: got %d bytes, want %d", len(content), len(original))
				}
			})
		}
	}
}

func TestRepairPreservesCompleteTailAtValidationLimit(t *testing.T) {
	const limit = 2 * 1024 * 1024
	record := `{"payload":"` + strings.Repeat("x", limit-len(`{"payload":""}`)) + `"}`
	path := filepath.Join(t.TempDir(), "limit.jsonl")
	if err := os.WriteFile(path, []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if repaired, err := journal.RepairIncompleteTail(file); !repaired || err != nil {
		t.Fatalf("complete tail at limit: repaired=%v err=%v", repaired, err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != record+"\n" {
		t.Fatal("complete tail at limit was not preserved")
	}
}

func TestRepairCompleteTailRespectsJournalCapacity(t *testing.T) {
	const record = `{"event_id":"saved","value":1}`
	for _, size := range []int64{journal.MaxJournalBytes - 1, journal.MaxJournalBytes, journal.MaxJournalBytes + 1} {
		t.Run(fmt.Sprintf("bytes=%d", size), func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "capacity-*.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			// Blank lines are valid journal input; keep the fixture's memory bounded.
			block := bytes.Repeat([]byte{'\n'}, 64*1024)
			for remaining := size - int64(len(record)); remaining > 0; {
				n := min(remaining, int64(len(block)))
				if _, err := file.Write(block[:n]); err != nil {
					t.Fatal(err)
				}
				remaining -= n
			}
			if _, err := io.WriteString(file, record); err != nil {
				t.Fatal(err)
			}
			digest := func(length int64) []byte {
				t.Helper()
				hash := sha256.New()
				if n, err := io.Copy(hash, io.NewSectionReader(file, 0, length)); err != nil || n != length {
					t.Fatalf("hash journal: bytes=%d err=%v, want %d", n, err, length)
				}
				return hash.Sum(nil)
			}
			before := digest(size)
			for attempt := 0; attempt < 2; attempt++ {
				repaired, repairErr := journal.RepairIncompleteTail(file)
				wantSize := size
				if size < journal.MaxJournalBytes {
					wantSize++
					if repairErr != nil || repaired != (attempt == 0) {
						t.Errorf("repair with one byte available: repaired=%v err=%v attempt=%d", repaired, repairErr, attempt)
					}
					var delimiter [1]byte
					if _, err := file.ReadAt(delimiter[:], size); err != nil || delimiter[0] != '\n' {
						t.Errorf("missing final newline: %q err=%v", delimiter, err)
					}
				} else if repaired || !errors.Is(repairErr, journal.ErrCapacity) {
					t.Errorf("repair exceeded capacity: repaired=%v err=%v", repaired, repairErr)
				}
				info, err := file.Stat()
				if err != nil {
					t.Fatal(err)
				}
				if info.Size() != wantSize || !bytes.Equal(digest(size), before) {
					t.Fatalf("repair changed original content or unexpected size: got %d, want %d", info.Size(), wantSize)
				}
			}
		})
	}
}

func TestRepairPreservesSingleCompleteRecord(t *testing.T) {
	cases := map[string]string{
		"object":          `{"event_id":"first","value":1}`,
		"escaped newline": `{"event_id":"first","message":"line\nnext"}`,
		"whitespace":      " \t{\"event_id\":\"first\"} \t",
		"carriage return": "\r \t{\"event_id\":\"first\"}\t \r",
		"Unicode string":  "{\"event_id\":\"电机\u00a0\u2003\"}",
		"multiple blocks": `{"payload":"` + strings.Repeat("x", 9000) + `"}`,
	}
	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			if err := os.WriteFile(path, []byte(record), 0600); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(path, os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			repaired, err := journal.RepairIncompleteTail(file)
			if err != nil || !repaired {
				t.Fatalf("repair = %v, %v", repaired, err)
			}
			want := record + "\n"
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != want {
				t.Fatalf("complete record was changed: got %d bytes, want %d", len(content), len(want))
			}
			position, err := file.Seek(0, io.SeekCurrent)
			if err != nil || position != int64(len(want)) {
				t.Fatalf("write offset = %d, %v; want %d", position, err, len(want))
			}
			if repaired, err := journal.RepairIncompleteTail(file); repaired || err != nil {
				t.Fatalf("second repair = %v, %v; want unchanged", repaired, err)
			}
			const nextRecord = "{\"event_id\":\"second\"}\n"
			if err := journal.AppendSynced(file, []byte(nextRecord)); err != nil {
				t.Fatal(err)
			}
			content, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != want+nextRecord {
				t.Fatal("append after recovery overwrote the first record")
			}
		})
	}
}

func TestRepairTruncatesIncompleteUTF8TailAfterSavedRecord(t *testing.T) {
	const saved = "{\"event_id\":\"saved\"}\n"
	for _, tail := range []string{"{\"device_id\":\"\xe7", "{\"device_id\":\"\xff\""} {
		t.Run(fmt.Sprintf("%x", tail), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "incomplete.jsonl")
			if err := os.WriteFile(path, []byte(saved+tail), 0600); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(path, os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if repaired, err := journal.RepairIncompleteTail(file); !repaired || err != nil {
				t.Fatalf("incomplete tail repair=%v error=%v", repaired, err)
			}
			content, err := os.ReadFile(path)
			if err != nil || string(content) != saved {
				t.Fatalf("saved record changed: %q error=%v", content, err)
			}
		})
	}
}
