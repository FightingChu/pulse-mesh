package journal_test

import (
	"bytes"
	"encoding/json"
	"errors"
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

func TestStoresLocateInvalidRecordsByPhysicalLine(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		kind   string
		record string
		open   func(string) error
	}{
		{"samples", "sample", `{"device_id":"motor-01","metric":"v","value":1}`, func(path string) error {
			store, err := ingest.OpenStore(path)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"diagnoses", "diagnosis", `{"device_id":"motor-01","fault":"normal"}`, func(path string) error {
			store, err := diagnose.OpenStore(path, 10)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
		{"alerts", "alert", `{"type":"create","alert":{"id":"alert-1","device_id":"motor-01"}}`, func(path string) error {
			store, err := alerts.OpenStore(path, time.Minute)
			if err == nil {
				defer store.Close()
			}
			return err
		}},
	} {
		cases := []struct{ name, record, reason string }{
			{"invalid-json", `{"invalid":}`, "invalid character"},
			{"invalid-utf8", "{\"unused\":\"\xff\"}", "UTF-8"},
			{"unpaired-escape", `{"unused":"\ud800"}`, "surrogate"},
			{"null", "null", "null"},
			{"oversized", `{"padding":"` + strings.Repeat("x", 2*1024*1024) + `"}`, "token too long"},
		}
		if scenario.name == "alerts" {
			cases[3].reason = "unknown alert journal record"
			cases = append(cases, struct{ name, record, reason string }{"missing-alert", `{"type":"create"}`, "has no alert"},
				struct{ name, record, reason string }{"missing-event-key", `{"type":"dedup"}`, "has no event key"},
				struct{ name, record, reason string }{"unknown-type", `{"type":"unknown"}`, "unknown alert journal record"})
		}
		for _, invalid := range cases {
			for _, ending := range []string{"\n", "\r\n"} {
				t.Run(fmt.Sprintf("%s/%s/ending=%q", scenario.name, invalid.name, ending), func(t *testing.T) {
					for _, prefix := range []string{"", "\n" + scenario.record + "\r\n\r\n"} {
						line := strings.Count(prefix, "\n") + 1
						path := filepath.Join(t.TempDir(), scenario.name+".jsonl")
						original := []byte(prefix + invalid.record + ending)
						if err := os.WriteFile(path, original, 0600); err != nil {
							t.Fatal(err)
						}
						for attempt := 0; attempt < 2; attempt++ {
							err := scenario.open(path)
							location := fmt.Sprintf("%s store line %d:", scenario.kind, line)
							if err == nil || !strings.Contains(err.Error(), location) || !strings.Contains(err.Error(), invalid.reason) {
								t.Errorf("attempt %d: error=%v, want %q and %q", attempt, err, location, invalid.reason)
							}
							if invalid.name == "invalid-json" {
								var syntaxError *json.SyntaxError
								if !errors.As(err, &syntaxError) {
									t.Errorf("syntax error lost its cause: %v", err)
								}
							}
							content, readErr := os.ReadFile(path)
							if readErr != nil || !bytes.Equal(content, original) {
								t.Fatalf("rejected journal changed: error=%v", readErr)
							}
						}
					}
				})
			}
		}
	}
}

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
