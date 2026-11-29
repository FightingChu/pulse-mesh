package journal_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"pulse-mesh/cloud/internal/journal"
)

func TestRepairIncompleteTailKeepsCompleteRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{\"ok\":1}\n{\"partial\":"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	repaired, err := journal.RepairIncompleteTail(file)
	if err != nil || !repaired {
		t.Fatalf("repair = %v, %v", repaired, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "{\"ok\":1}\n" {
		t.Fatalf("file after repair = %q", got)
	}
}

type failingSyncFile struct {
	*os.File
}

func (f failingSyncFile) Sync() error {
	return errors.New("simulated sync failure")
}

func TestAppendSyncedRollsBackWhenSyncFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{\"ok\":1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	err = journal.AppendSynced(failingSyncFile{file}, []byte("{\"new\":2}\n"))
	if err == nil {
		t.Fatal("expected sync failure")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "{\"ok\":1}\n" {
		t.Fatalf("journal after rollback = %q", got)
	}
}

type rollbackSeekFile struct {
	*os.File
	writeErr  error
	seekErr   error
	syncErr   error
	seekCalls int
	syncSizes []int64
}

func (f *rollbackSeekFile) Write(record []byte) (int, error) {
	n, err := f.File.Write(record[:3])
	if err != nil {
		return n, err
	}
	return n, f.writeErr
}

func (f *rollbackSeekFile) Seek(offset int64, whence int) (int64, error) {
	f.seekCalls++
	if f.seekCalls == 2 && f.seekErr != nil {
		return 0, f.seekErr
	}
	return f.File.Seek(offset, whence)
}

func (f *rollbackSeekFile) Sync() error {
	info, err := f.File.Stat()
	if err != nil {
		return err
	}
	f.syncSizes = append(f.syncSizes, info.Size())
	if f.syncErr != nil {
		return f.syncErr
	}
	return f.File.Sync()
}

func TestRollbackSyncsTruncationDespiteSeekFailure(t *testing.T) {
	writeFailure := errors.New("partial write failed")
	seekFailure := errors.New("rollback seek failed")
	syncFailure := errors.New("rollback sync failed")
	for _, writeErr := range []error{nil, writeFailure} {
		for _, syncErr := range []error{nil, syncFailure} {
			t.Run(fmt.Sprintf("writeError=%v/syncError=%v", writeErr != nil, syncErr != nil), func(t *testing.T) {
				const original = "{\"saved\":1}\n"
				path := filepath.Join(t.TempDir(), "events.jsonl")
				if err := os.WriteFile(path, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
				file, err := os.OpenFile(path, os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				injected := &rollbackSeekFile{File: file, writeErr: writeErr, seekErr: seekFailure, syncErr: syncErr}
				err = journal.AppendSynced(injected, []byte("{\"new\":2}\n"))
				wantWriteErr := writeErr
				if wantWriteErr == nil {
					wantWriteErr = io.ErrShortWrite
				}
				for _, want := range []error{wantWriteErr, seekFailure, syncErr} {
					if want != nil && !errors.Is(err, want) {
						t.Errorf("returned error %v does not retain %v", err, want)
					}
				}
				if len(injected.syncSizes) != 1 || injected.syncSizes[0] != int64(len(original)) {
					t.Errorf("rollback sync sizes = %v, want one sync after truncation to %d", injected.syncSizes, len(original))
				}
				content, readErr := os.ReadFile(path)
				if readErr != nil || string(content) != original {
					t.Fatalf("rollback content = %q, error=%v", content, readErr)
				}
				if syncErr == nil {
					const next = "{\"retry\":3}\n"
					if err := journal.AppendSynced(file, []byte(next)); err != nil {
						t.Fatal(err)
					}
					content, readErr = os.ReadFile(path)
					if readErr != nil || string(content) != original+next {
						t.Fatalf("retry content = %q, error=%v", content, readErr)
					}
				}
			})
		}
	}
}

func TestConcurrentAppendsRemainWholeJSONLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	const writers = 32
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for i := 0; i < writers; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			line := []byte(fmt.Sprintf("{\"writer\":%d,\"payload\":\"%s\"}\n", index, strings.Repeat("x", 4096)))
			if err := journal.AppendSynced(file, line); err != nil {
				t.Errorf("append writer %d: %v", index, err)
			}
		}(i)
	}
	wait.Wait()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(lines) != writers {
		t.Fatalf("line count = %d, want %d", len(lines), writers)
	}
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("corrupt JSONL record: %v", err)
		}
	}
}

func TestAppendSyncedRejectsCapacityWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := journal.AppendSyncedLimit(file, []byte("12345"), 4); !errors.Is(err, journal.ErrCapacity) {
		t.Fatalf("append error = %v, want ErrCapacity", err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() != 0 {
		t.Fatalf("size = %v, err=%v; want empty file", info.Size(), err)
	}
}

func TestRepairIncompleteOnlyRecordTruncatesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{\"partial\":"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	repaired, err := journal.RepairIncompleteTail(file)
	if err != nil || !repaired {
		t.Fatalf("repair = %v, %v", repaired, err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() != 0 {
		t.Fatalf("size = %v, err=%v", info.Size(), err)
	}
}

func TestRepairAddsNewlineToCompleteJSONTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{\"ok\":1}\n{\"last\":2}"), 0600); err != nil {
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
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "{\"ok\":1}\n{\"last\":2}\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestRepairCompleteFileDoesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	repaired, err := journal.RepairIncompleteTail(file)
	if err != nil || repaired {
		t.Fatalf("repair = %v, %v", repaired, err)
	}
}
