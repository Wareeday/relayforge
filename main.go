package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

//go:embed demo.html
var console string

type service struct {
	key                      string
	mu                       sync.Mutex
	window                   time.Time
	requests                 int
	slots                    chan struct{}
	docs                     map[string]json.RawMessage
	count, tokens, anomalies int64
}

func worker(ctx context.Context, op string, in, out any) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	path := os.Getenv("WORKER")
	if path == "" {
		path = "./target/release/relay-worker"
	}
	cmd := exec.CommandContext(ctx, path, op)
	cmd.Stdin = bytes.NewReader(data)
	result, err := cmd.Output()
	if err != nil {
		return err
	}
	return json.Unmarshal(result, out)
}
func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	reply(w, status, map[string]string{"error": msg})
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid or oversized JSON")
		return false
	}
	return true
}
func (s *service) allow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.window) >= time.Minute {
		s.window = time.Now()
		s.requests = 0
	}
	s.requests++
	return s.requests <= 60
}
func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" && r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		preview := "0"
		if os.Getenv("PREVIEW") == "1" {
			preview = "1"
		}
		io.WriteString(w, strings.Replace(console, "PREVIEW_FLAG", preview, 1))
		return
	}
	if r.URL.Path == "/health" {
		reply(w, 200, "alive")
		return
	}
	if s.key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.key)) != 1 {
		fail(w, 401, "invalid key")
		return
	}
	if !s.allow() {
		fail(w, 429, "minute quota exhausted")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		fail(w, 503, "busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	switch r.Method + " " + r.URL.Path {
	case "POST /workflow":
		s.workflow(w, r)
	case "POST /events":
		s.events(w, r)
	case "GET /stats":
		s.mu.Lock()
		stats := map[string]int64{"events": s.count, "tokens": s.tokens, "anomalies": s.anomalies, "documents": int64(len(s.docs))}
		s.mu.Unlock()
		reply(w, 200, stats)
	case "POST /documents":
		s.documents(w, r)
	case "POST /crawl":
		s.crawl(w, r)
	case "POST /ask":
		s.ask(w, r)
	default:
		fail(w, 404, "unknown route")
	}
}

type step struct {
	Language string `json:"language"`
	Code     string `json:"code"`
}

func (s *service) workflow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Steps []step
		Input json.RawMessage
	}
	if !decode(w, r, &req) {
		return
	}
	if len(req.Steps) < 1 || len(req.Steps) > 4 {
		fail(w, 400, "expected one to four steps")
		return
	}
	for _, st := range req.Steps {
		if strings.TrimSpace(st.Code) == "" {
			fail(w, 400, "workflow step code must not be blank")
			return
		}
		if (st.Language != "python" && st.Language != "javascript") || len(st.Code) > 16000 || strings.ContainsRune(st.Code, 0) {
			fail(w, 400, "invalid step")
			return
		}
	}
	value := req.Input
	for i, st := range req.Steps {
		var result struct {
			Error  string
			Output json.RawMessage
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := worker(ctx, "run", map[string]any{"language": st.Language, "code": st.Code, "input": value}, &result)
		cancel()
		if err != nil || result.Error != "" || len(result.Output) == 0 {
			if result.Error == "" {
				result.Error = "worker failed"
			}
			reply(w, 502, map[string]any{"step": i + 1, "error": result.Error})
			return
		}
		value = result.Output
		if r.Context().Err() != nil {
			return
		}
	}
	reply(w, 200, map[string]any{"output": value})
}

type event struct {
	Message string `json:"message"`
	Tokens  uint32 `json:"tokens"`
	Latency uint32 `json:"latency_ms"`
}

func (s *service) events(w http.ResponseWriter, r *http.Request) {
	var batch []event
	if !decode(w, r, &batch) {
		return
	}
	if len(batch) == 0 || len(batch) > 1000 {
		fail(w, 400, "expected 1 to 1000 events")
		return
	}
	for _, e := range batch {
		if strings.TrimSpace(e.Message) == "" {
			fail(w, 400, "event message must not be blank")
			return
		}
	}
	var out []struct {
		event
		Anomaly bool `json:"anomaly"`
	}
	if worker(r.Context(), "clean", batch, &out) != nil {
		fail(w, 502, "worker failed")
		return
	}
	s.mu.Lock()
	for _, e := range out {
		s.count++
		s.tokens += int64(e.Tokens)
		if e.Anomaly {
			s.anomalies++
		}
	}
	s.mu.Unlock()
	reply(w, 200, out)
}
func newService(key string) *service {
	return &service{key: key, slots: make(chan struct{}, 4), docs: make(map[string]json.RawMessage)}
}
func main() {
	key := os.Getenv("API_KEY")
	if len(key) < 24 {
		log.Fatal("set API_KEY to at least 24 characters")
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	server := http.Server{Addr: addr, Handler: newService(key), ReadTimeout: 10 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second}
	log.Print("RelayForge listening on ", server.Addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
