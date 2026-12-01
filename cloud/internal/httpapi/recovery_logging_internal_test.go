package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRecoveryReplacesUncommittedBodyHeaders(t *testing.T) {
	for _, headers := range []struct{ length, encoding, transfer string }{
		{"0", "", ""}, {"1", "", ""}, {"128", "", ""}, {"", "gzip", ""}, {"128", "gzip", ""},
		{"", "", "gzip"}, {"128", "gzip", "gzip"}, {"", "", "chunked"}, {"", "", "identity"},
	} {
		for _, informational := range []bool{false, true} {
			t.Run(fmt.Sprintf("length=%s/encoding=%s/transfer=%s/informational=%v", headers.length, headers.encoding, headers.transfer, informational), func(t *testing.T) {
				metrics := NewMetrics()
				completed := make(chan struct{})
				handler := withLogging(metrics, withCORS(withRecovery(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					writer.Header().Set("Content-Type", "text/plain")
					if headers.length != "" {
						writer.Header().Set("Content-Length", headers.length)
					}
					if headers.encoding != "" {
						writer.Header().Set("Content-Encoding", headers.encoding)
					}
					if headers.transfer != "" {
						writer.Header().Set("Transfer-Encoding", headers.transfer)
					}
					if informational {
						writer.WriteHeader(http.StatusEarlyHints)
					}
					panic("render failed before body commit")
				}))))
				server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
					defer close(completed)
					handler.ServeHTTP(writer, request)
				}))
				defer server.Close()
				response, err := server.Client().Get(server.URL + "/panic")
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				body, readErr := io.ReadAll(response.Body)
				<-completed
				if readErr != nil {
					t.Errorf("recovery body read failed: %v", readErr)
				}
				var payload map[string]string
				if err := json.Unmarshal(body, &payload); err != nil || payload["error"] != "internal error" {
					t.Errorf("incomplete recovery JSON: body=%q error=%v", body, err)
				}
				if response.StatusCode != http.StatusInternalServerError || metrics.counts["GET|unmatched|500"] != 1 {
					t.Errorf("status=%d metrics=%v, want 500", response.StatusCode, metrics.counts)
				}
				if response.Header.Get("Content-Encoding") != "" || response.Uncompressed {
					t.Error("JSON recovery retained the original body's encoding")
				}
				if response.Header.Get("Content-Type") != "application/json" || response.Header.Get("Access-Control-Allow-Origin") != "*" {
					t.Errorf("recovery lost JSON or CORS headers: %v", response.Header)
				}
			})
		}
	}
}

func TestLoggingPreservesCommittedStatusWhenHandlerPanics(t *testing.T) {
	metrics := NewMetrics()
	inner := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/health" {
			writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
			return
		}
		writer.Header().Set("Content-Length", "128")
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer, "partial response")
		panic("render failed after response started")
	})
	server := httptest.NewServer(withLogging(metrics, withRecovery(inner)))
	defer server.Close()
	response, err := server.Client().Post(server.URL+"/panic", "application/json", nil)
	if err != nil {
		if response != nil {
			response.Body.Close()
		}
		if !errors.Is(err, io.EOF) {
			t.Fatalf("incomplete response error = %v, want EOF", err)
		}
	} else {
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusCreated || string(body) != "partial response" || !errors.Is(readErr, io.ErrUnexpectedEOF) {
			t.Fatalf("status=%d body=%q error=%v; want interrupted 201 response", response.StatusCode, body, readErr)
		}
	}
	if len(metrics.counts) != 1 || metrics.counts[`POST|unmatched|201`] != 1 {
		t.Fatalf("panic request metrics=%v, want original 201", metrics.counts)
	}
	health, err := server.Client().Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer health.Body.Close()
	var healthBody map[string]string
	if err := json.NewDecoder(health.Body).Decode(&healthBody); err != nil {
		t.Fatal(err)
	}
	if health.StatusCode != http.StatusOK || healthBody["status"] != "ok" {
		t.Fatalf("server after abort = %d %+v", health.StatusCode, healthBody)
	}
}

func TestLoggingKeepsRecoveryBeforeResponseCommit(t *testing.T) {
	metrics := NewMetrics()
	response := httptest.NewRecorder()
	handler := withLogging(metrics, withRecovery(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("render failed before response started")
	})))
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/panic", nil))
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || body["error"] != "internal error" {
		t.Fatalf("recovery response = %d %+v", response.Code, body)
	}
	if len(metrics.counts) != 1 || metrics.counts[`GET|unmatched|500`] != 1 {
		t.Fatalf("recovery metrics=%v, want 500", metrics.counts)
	}
}

func TestLoggingPreservesCommittedStatusOnAbortedPanic(t *testing.T) {
	metrics := NewMetrics()
	response := httptest.NewRecorder()
	handler := withLogging(metrics, withRecovery(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(writer, "partial response")
		panic("handler aborted")
	})))
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/partial", nil))
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("recovered panic = %v, want ErrAbortHandler", recovered)
	}
	if response.Code != http.StatusCreated || response.Body.String() != "partial response" {
		t.Fatalf("aborted response = %d %q", response.Code, response.Body.String())
	}
	if len(metrics.counts) != 1 || metrics.counts[`POST|unmatched|201`] != 1 {
		t.Fatalf("metrics %v do not preserve the committed status", metrics.counts)
	}
}
