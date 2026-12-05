package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"unicode/utf8"

	"pulse-mesh/cloud/internal/jsoncheck"
)

const scanChunk = 4096
const maxJournalRecordBytes = 2 * 1024 * 1024
const MaxJournalBytes = 256 * 1024 * 1024

var appendLocks sync.Map
var ErrCapacity = errors.New("journal capacity reached")
var ErrClosed = errors.New("journal is closed")

type SyncFile interface {
	Stat() (os.FileInfo, error)
	Seek(int64, int) (int64, error)
	Write([]byte) (int, error)
	Sync() error
	Truncate(int64) error
}

func RepairIncompleteTail(file *os.File) (bool, error) {
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	size := info.Size()
	if size == 0 {
		return false, nil
	}
	var last [1]byte
	if _, err := file.ReadAt(last[:], size-1); err != nil {
		return false, err
	}
	if last[0] == '\n' {
		_, err := file.Seek(0, io.SeekEnd)
		return false, err
	}
	start, err := tailRecordStart(file, size)
	if err != nil {
		return false, err
	}
	return repairTailRecord(file, start, size)
}

func tailRecordStart(reader io.ReaderAt, size int64) (int64, error) {
	buffer := make([]byte, scanChunk)
	minimum := max(int64(0), size-maxJournalRecordBytes-1)
	for end := size; end > minimum; {
		start := max(end-scanChunk, minimum)
		length := int(end - start)
		n, err := reader.ReadAt(buffer[:length], start)
		if err != nil && (!errors.Is(err, io.EOF) || n != length) {
			return 0, err
		}
		if n != length {
			return 0, io.ErrUnexpectedEOF
		}
		for i := length - 1; i >= 0; i-- {
			if buffer[i] == '\n' {
				return start + int64(i) + 1, nil
			}
		}
		end = start
	}
	if size > maxJournalRecordBytes {
		return 0, fmt.Errorf("journal tail exceeds %d-byte validation limit", maxJournalRecordBytes)
	}
	return 0, nil
}

func repairTailRecord(file *os.File, start, size int64) (bool, error) {
	tailLength := size - start
	if tailLength > maxJournalRecordBytes {
		return false, fmt.Errorf("journal tail exceeds %d-byte validation limit", maxJournalRecordBytes)
	}
	if tailLength > 0 {
		tail := make([]byte, int(tailLength))
		if _, err := file.ReadAt(tail, start); err != nil {
			return false, err
		}
		if json.Valid(bytes.TrimSpace(tail)) {
			if !utf8.Valid(tail) {
				return false, fmt.Errorf("journal tail must be valid UTF-8")
			}
			if !json.Valid(tail) {
				return false, fmt.Errorf("journal tail contains non-JSON whitespace")
			}
			if !jsoncheck.ValidSurrogatePairs(tail) {
				return false, fmt.Errorf("journal tail contains an invalid Unicode escape or unpaired surrogate")
			}
			if _, err := file.Seek(0, io.SeekEnd); err != nil {
				return false, err
			}
			if written, err := file.Write([]byte{'\n'}); err != nil {
				return false, err
			} else if written != 1 {
				return false, io.ErrShortWrite
			}
			if err := file.Sync(); err != nil {
				return false, err
			}
			return true, nil
		}
	}
	if err := file.Truncate(start); err != nil {
		return false, err
	}
	if err := file.Sync(); err != nil {
		return false, err
	}
	_, err := file.Seek(0, io.SeekEnd)
	return true, err
}

func AppendSynced(file SyncFile, record []byte) error {
	return AppendSyncedLimit(file, record, MaxJournalBytes)
}

func AppendSyncedLimit(file SyncFile, record []byte, maxBytes int64) error {
	if regularFile, ok := file.(*os.File); ok {
		lockValue, _ := appendLocks.LoadOrStore(regularFile.Name(), &sync.Mutex{})
		lock := lockValue.(*sync.Mutex)
		lock.Lock()
		defer lock.Unlock()
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	start := info.Size()
	if maxBytes > 0 && start+int64(len(record)) > maxBytes {
		return ErrCapacity
	}
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	n, writeErr := file.Write(record)
	if writeErr == nil && n != len(record) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if writeErr == nil {
		return nil
	}
	truncateErr := file.Truncate(start)
	_, seekErr := file.Seek(0, io.SeekEnd)
	if truncateErr != nil {
		return errors.Join(writeErr, fmt.Errorf("rollback incomplete journal record: %w", truncateErr))
	}
	if seekErr != nil {
		writeErr = errors.Join(writeErr, fmt.Errorf("seek journal after rollback: %w", seekErr))
	}
	if syncErr := file.Sync(); syncErr != nil {
		writeErr = errors.Join(writeErr, fmt.Errorf("sync journal rollback: %w", syncErr))
	}
	return writeErr
}
