package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func call(s *service, path, data string) *httptest.ResponseRecorder {
	method := "POST"
	if path == "/stats" {
		method = "GET"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(data))
	r.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func check(t *testing.T, s *service, path, data, want string) {
	t.Helper()
	w := call(s, path, data)
	if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
func TestLimits(t *testing.T) {
	s := newService("test")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/stats", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	if call(s, "/workflow", `{"steps":[{"language":"sh","code":"exit"}]}`).Code != 400 {
		t.Fatal("invalid language accepted")
	}
	if call(s, "/events", "[]{}").Code != 400 {
		t.Fatal("trailing data accepted")
	}
	s.requests = 60
	if call(s, "/stats", "").Code != 429 {
		t.Fatal("quota")
	}
}
func TestTelemetry(t *testing.T) {
	s := newService("test")
	check(t, s, "/events", `[{"message":"name@example.com","tokens":9000,"latency_ms":50}]`, "[EMAIL]")
	check(t, s, "/stats", "", "\"anomalies\":1")
}
func TestRetrieval(t *testing.T) {
	t.Setenv("OLLAMA_MODEL", "")
	s := newService("test")
	check(t, s, "/documents", `{"id":"guide","text":"Refunds take five days."}`, "guide")
	check(t, s, "/ask", `{"query":"refunds"}`, "five days")
	check(t, s, "/documents", `{"id":"guide","text":"Shipping takes two days."}`, "guide")
	check(t, s, "/ask", `{"query":"refunds"}`, "No matching")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v struct{ Prompt string }
		json.NewDecoder(r.Body).Decode(&v)
		if !strings.Contains(v.Prompt, "two days") {
			t.Error("missing context")
		}
		w.Write([]byte(`{"response":"Two days [guide]"}`))
	}))
	defer server.Close()
	t.Setenv("OLLAMA_MODEL", "demo")
	t.Setenv("OLLAMA_URL", server.URL)
	check(t, s, "/ask", `{"query":"shipping"}`, "Two days [guide]")
}
func TestCrawl(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("Delivery policy")) }))
	defer srv.Close()
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	t.Setenv("SOURCES", `{"guide":"`+srv.URL+`","blocked":"http://localhost"}`)
	check(t, newService("test"), "/crawl", "", "\"blocked\":false,\"guide\":true")
}
func TestSandbox(t *testing.T) {
	if os.Getenv("LIVE_DOCKER") != "1" {
		t.Skip("requires local runtime images")
	}
	s := newService("test")
	check(t, s, "/workflow", `{"input":20,"steps":[{"language":"python","code":"import json,sys; print(json.load(sys.stdin)+1)"},{"language":"javascript","code":"console.log(JSON.parse(require('fs').readFileSync(0,'utf8'))*2)"}]}`, "\"output\":42")
	if call(s, "/workflow", `{"steps":[{"language":"python","code":"while True: pass"}]}`).Code != 502 {
		t.Fatal("missing timeout")
	}
}
func BenchmarkBatch(b *testing.B) {
	batch := bytes.Repeat([]byte(`{"message":"call ops@example.org","tokens":42,"latency_ms":20},`), 100)
	data := "[" + string(batch[:len(batch)-1]) + "]"
	s := newService("test")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.requests = 0
		if w := call(s, "/events", data); w.Code != 200 {
			b.Fatal(w.Body.String())
		}
	}
	b.ReportMetric(float64(b.N)*100/b.Elapsed().Seconds(), "events/s")
}
func BenchmarkAsk(b *testing.B) {
	s := newService("test")
	b.Setenv("OLLAMA_MODEL", "")
	if call(s, "/documents", `{"id":"test","text":"`+strings.Repeat("policy refund days ", 1000)+`"}`).Code != 200 {
		b.Fatal("index")
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.requests = 0
		if w := call(s, "/ask", `{"query":"refund"}`); w.Code != 200 {
			b.Fatal("query")
		}
	}
	b.ReportMetric(float64(b.N)*float64(time.Second)/float64(b.Elapsed()), "queries/s")
}

// Exercise orchestration without interpreting any submitted code.
func TestWorkflowBridge(t *testing.T) {
	dir := t.TempDir()
	fake := dir + "/worker"
	script := `#!/bin/sh
test "$1" = run || exit 1
payload=$(cat)
case "$payload" in
 *'"code":"  first  "'*'"input":20'*) echo '{"output":21}' ;;
 *'"input":21'*) echo '{"output":42}' ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKER", fake)
	check(t, newService("test"), "/workflow", `{"input":20,"steps":[{"language":"python","code":"  first  "},{"language":"javascript","code":"second"}]}`, "\"output\":42")
}

func TestRejectBlankContentBeforeCallingWorker(t *testing.T) {
	t.Setenv("WORKER", t.TempDir()+"/missing")
	s := newService("test")
	for _, blank := range []string{"", "  ", "\t\n", "\u2003"} {
		workflow, _ := json.Marshal(map[string][]step{"steps": {
			{Language: "python", Code: "print(1)"},
			{Language: "javascript", Code: blank},
		}})
		events, _ := json.Marshal([]event{{Message: "ready"}, {Message: blank}})
		for _, tc := range []struct {
			path  string
			body  []byte
			field string
		}{
			{"/workflow", workflow, "code"},
			{"/events", events, "message"},
		} {
			w := call(s, tc.path, string(tc.body))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.field) {
				t.Errorf("%s with %q: got %d %s", tc.path, blank, w.Code, w.Body.String())
			}
		}
	}
}
