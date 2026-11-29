package journal

import (
	"errors"
	"strings"
	"testing"
)

type boundedTailReader struct {
	size, delimiter, readBytes int64
}

func (r *boundedTailReader) ReadAt(buffer []byte, offset int64) (int, error) {
	r.readBytes += int64(len(buffer))
	if r.readBytes > maxJournalRecordBytes+1 {
		return 0, errors.New("test reader: exceeded tail scan budget")
	}
	if offset < 0 || offset+int64(len(buffer)) > r.size {
		return 0, errors.New("test reader: read outside file")
	}
	for index := range buffer {
		buffer[index] = 'x'
		if offset+int64(index) == r.delimiter {
			buffer[index] = '\n'
		}
	}
	return len(buffer), nil
}

func TestTailScanStopsAtValidationBoundary(t *testing.T) {
	const limit = maxJournalRecordBytes
	const large = 1 << 40
	for _, scenario := range []struct {
		name              string
		size, delimiter   int64
		wantStart         int64
		wantOversizedTail bool
	}{
		{"small only record", 17, -1, 0, false},
		{"limit only record", limit, -1, 0, false},
		{"limit with prefix", large, large - limit - 1, large - limit, false},
		{"small tail with large prefix", large, large - 18, large - 17, false},
		{"oversized only record", limit + 1, -1, 0, true},
		{"oversized tail with prefix", large, large - limit - 2, 0, true},
		{"large unterminated record", large, -1, 0, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			reader := &boundedTailReader{size: scenario.size, delimiter: scenario.delimiter}
			start, err := tailRecordStart(reader, scenario.size)
			if scenario.wantOversizedTail {
				if err == nil || !strings.Contains(err.Error(), "validation limit") {
					t.Errorf("oversized tail error=%v, want validation limit", err)
				}
			} else if err != nil || start != scenario.wantStart {
				t.Errorf("tail start=%d error=%v, want %d", start, err, scenario.wantStart)
			}
			if reader.readBytes > min(scenario.size, int64(limit+1)) {
				t.Errorf("read %d bytes for a tail limited to %d", reader.readBytes, limit)
			}
		})
	}
}
