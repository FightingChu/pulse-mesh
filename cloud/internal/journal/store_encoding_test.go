package journal_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pulse-mesh/cloud/internal/alerts"
	"pulse-mesh/cloud/internal/diagnose"
	"pulse-mesh/cloud/internal/ingest"
)

func TestStoresRejectInvalidUTF8WithoutChangingRecords(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		record string
		open   func(string) ([]string, error)
	}{
		{"samples", `{"device_id":"identity","event_id":"identity","metric":"v","value":0,"unused":"identity"}`, func(path string) ([]string, error) {
			store, err := ingest.OpenStore(path)
			if err != nil {
				return nil, err
			}
			defer store.Close()
			item := store.List("", 1)[0]
			return []string{item.DeviceID, item.EventID}, nil
		}},
		{"diagnoses", `{"device_id":"identity","event_id":"identity","fault":"normal","unused":"identity"}`, func(path string) ([]string, error) {
			store, err := diagnose.OpenStore(path, 10)
			if err != nil {
				return nil, err
			}
			defer store.Close()
			item := store.List("", 1)[0]
			return []string{item.DeviceID, item.EventID}, nil
		}},
		{"alerts", `{"type":"create","alert":{"id":"alert-1","device_id":"identity","event_id":"identity"},"unused":"identity"}`, func(path string) ([]string, error) {
			store, err := alerts.OpenStore(path, time.Minute)
			if err != nil {
				return nil, err
			}
			defer store.Close()
			item := store.List("", true)[0]
			return []string{item.DeviceID, item.EventID}, nil
		}},
	} {
		for _, field := range []string{"device_id", "event_id", "unused"} {
			for _, invalid := range []string{"\xff", "\xe7", "\xc0\xaf", "\xed\xa0\x80"} {
				for _, newline := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/%x/newline=%v", scenario.name, field, invalid, newline), func(t *testing.T) {
						record := strings.Replace(scenario.record, `"`+field+`":"identity"`, `"`+field+`":"`+invalid+`"`, 1)
						if utf8.ValidString(record) {
							t.Fatal("fixture must contain invalid UTF-8")
						}
						original := []byte(scenario.record + "\n" + record)
						if newline {
							original = append(original, '\n')
						}
						path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
						if err := os.WriteFile(path, original, 0600); err != nil {
							t.Fatal(err)
						}
						for attempt := 0; attempt < 2; attempt++ {
							if items, err := scenario.open(path); err == nil || !strings.Contains(err.Error(), "UTF-8") {
								t.Errorf("attempt %d: invalid encoding restored as %q, error=%v", attempt, items, err)
							}
							content, err := os.ReadFile(path)
							if err != nil || !bytes.Equal(content, original) {
								t.Fatalf("rejected journal changed: error=%v bytes=%d, want %d", err, len(content), len(original))
							}
						}
					})
				}
			}
		}
		for _, field := range []string{"device_id", "event_id", "unused", "key"} {
			for _, invalid := range []string{`\ud800`, `\udc00`} {
				for _, newline := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/escape=%s/newline=%v", scenario.name, field, invalid, newline), func(t *testing.T) {
						record := strings.Replace(scenario.record, `"`+field+`":"identity"`, `"`+field+`":"`+invalid+`"`, 1)
						if field == "key" {
							record = strings.Replace(scenario.record, `"unused"`, `"`+invalid+`"`, 1)
						}
						original := []byte(scenario.record + "\n" + record)
						if newline {
							original = append(original, '\n')
						}
						path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
						if err := os.WriteFile(path, original, 0600); err != nil {
							t.Fatal(err)
						}
						for attempt := 0; attempt < 2; attempt++ {
							if items, err := scenario.open(path); err == nil || !strings.Contains(err.Error(), "surrogate") {
								t.Errorf("attempt %d: unpaired escape restored as %q, error=%v", attempt, items, err)
							}
							content, err := os.ReadFile(path)
							if err != nil || !bytes.Equal(content, original) {
								t.Fatalf("rejected journal changed: error=%v bytes=%d, want %d", err, len(content), len(original))
							}
						}
					})
				}
			}
		}
		for _, identity := range []string{"电机-�-😀", `\u7535\u673a-\ufffd-\ud83d\ude00`} {
			for _, newline := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/valid=%s/newline=%v", scenario.name, identity, newline), func(t *testing.T) {
					record := strings.ReplaceAll(scenario.record, "identity", identity)
					original := record
					if newline {
						original += "\n"
					}
					path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
					if err := os.WriteFile(path, []byte(original), 0600); err != nil {
						t.Fatal(err)
					}
					items, err := scenario.open(path)
					if err != nil || len(items) != 2 || items[0] != "电机-�-😀" || items[1] != "电机-�-😀" {
						t.Fatalf("valid identities changed: %q, err=%v", items, err)
					}
					content, err := os.ReadFile(path)
					if err != nil || string(content) != record+"\n" {
						t.Fatalf("valid record repair changed content: %q, err=%v", content, err)
					}
				})
			}
		}
		for _, newline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/literal-escape/newline=%v", scenario.name, newline), func(t *testing.T) {
				record := strings.ReplaceAll(scenario.record, "identity", `\\ud800`)
				original := record
				if newline {
					original += "\n"
				}
				path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
				if err := os.WriteFile(path, []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
				items, err := scenario.open(path)
				if err != nil || len(items) != 2 || items[0] != `\ud800` || items[1] != `\ud800` {
					t.Fatalf("literal escape changed: %q, err=%v", items, err)
				}
				content, err := os.ReadFile(path)
				if err != nil || string(content) != record+"\n" {
					t.Fatalf("valid record repair changed content: %q, err=%v", content, err)
				}
			})
		}
	}
}
