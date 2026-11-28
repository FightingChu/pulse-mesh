package httpapi

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestAccessLogEscapesRequestFields(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	for _, target := range []string{"/health", "/device%0Aforged%0D%09%1B%00", "/%22quoted%22/%E7%94%B5%E6%9C%BA"} {
		t.Run(target, func(t *testing.T) {
			output.Reset()
			request := httptest.NewRequest(http.MethodGet, target, nil)
			response := httptest.NewRecorder()
			handler := withLogging(NewMetrics(), http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(http.StatusNoContent)
			}))
			handler.ServeHTTP(response, request)
			text := output.String()
			if strings.Count(text, "\n") != 1 || strings.ContainsAny(text, "\r\t\x1b\x00") {
				t.Errorf("request fields broke the log record: %q", text)
			}
			want := strconv.Quote(request.Method) + " " + strconv.Quote(request.URL.Path) + " 204 "
			if !strings.Contains(text, want) {
				t.Errorf("missing escaped request fields %q in %q", want, text)
			}
			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want 204", response.Code)
			}
		})
	}
}

func TestRecoveryLogEscapesPanicFieldsAndKeepsStack(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	request := httptest.NewRequest(http.MethodGet, "/fault%0Aforged-path%1B", nil)
	response := httptest.NewRecorder()
	message := "failure\nforged-error\r\t\x1b\x00"
	withRecovery(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		panic(message)
	})).ServeHTTP(response, request)
	text := output.String()
	firstLine, stack, ok := strings.Cut(text, "\n")
	want := "panic " + strconv.Quote(request.Method) + " " + strconv.Quote(request.URL.Path) + ": " + strconv.Quote(message)
	if !ok || !strings.Contains(firstLine, want) || strings.ContainsAny(firstLine, "\r\t\x1b\x00") {
		t.Errorf("panic fields broke the log header: %q", firstLine)
	}
	if !strings.Contains(stack, "goroutine ") || !strings.Contains(stack, "runtime/debug.Stack") {
		t.Errorf("panic stack was lost: %q", stack)
	}
	var payload map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || payload["error"] != "internal error" {
		t.Fatalf("unexpected recovery response: %d %+v", response.Code, payload)
	}
}

func TestRecoveryLogsCommittedPanicBeforeAborting(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	for _, prefix := range []string{"", "partial response"} {
		t.Run(prefix, func(t *testing.T) {
			output.Reset()
			request := httptest.NewRequest(http.MethodPost, "/fault%0Aforged-path%1B", nil)
			response := httptest.NewRecorder()
			metrics := NewMetrics()
			message := "render failed\nforged-error\r\t\x1b\x00"
			handler := withLogging(metrics, withRecovery(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(http.StatusCreated)
				if prefix != "" {
					_, _ = writer.Write([]byte(prefix))
				}
				panic(message)
			})))
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				handler.ServeHTTP(response, request)
			}()
			if recovered != http.ErrAbortHandler {
				t.Errorf("recovered=%v, want ErrAbortHandler", recovered)
			}
			text := output.String()
			want := "panic " + strconv.Quote(request.Method) + " " + strconv.Quote(request.URL.Path) + ": " + strconv.Quote(message)
			if strings.Count(text, want) != 1 {
				t.Errorf("expected one escaped panic diagnostic %q in %q", want, text)
			}
			if !strings.Contains(text, "runtime/debug.Stack") || !strings.Contains(text, "goroutine ") {
				t.Errorf("committed panic lost its stack: %q", text)
			}
			if strings.ContainsAny(text, "\r\x1b\x00") || strings.Contains(text, "\nforged-") {
				t.Errorf("panic fields injected log records: %q", text)
			}
			if response.Code != http.StatusCreated || response.Body.String() != prefix || metrics.counts["POST|unmatched|201"] != 1 {
				t.Errorf("logging changed response or metrics: status=%d body=%q counts=%v", response.Code, response.Body.String(), metrics.counts)
			}
		})
	}
}

func TestRecoveryKeepsIntentionalAbortQuietWithLogging(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	response := httptest.NewRecorder()
	handler := withLogging(NewMetrics(), withRecovery(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte("partial response"))
		panic(http.ErrAbortHandler)
	})))
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/abort", nil))
	}()
	if recovered != http.ErrAbortHandler {
		t.Fatalf("recovered=%v, want ErrAbortHandler", recovered)
	}
	text := output.String()
	if strings.Count(text, "\n") != 1 || !strings.Contains(text, `"POST" "/abort" 201 `) {
		t.Errorf("intentional abort should emit only an access log: %q", text)
	}
	if response.Code != http.StatusCreated || response.Body.String() != "partial response" {
		t.Errorf("abort changed response: status=%d body=%q", response.Code, response.Body.String())
	}
}
