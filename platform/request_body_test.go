package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func deadlinePlatform(t *testing.T, core http.Handler) (*Server, string) {
	t.Helper()
	s := testPlatform(t, core)
	seedApplication(t, s)
	key := "disposable-deadline-test-key"
	if _, err := s.db.Exec("INSERT INTO api_keys(id,app_id,name,prefix,digest,services,created_at) VALUES('body-key','app','test','test',?,'[]',?)", digest(key), now()); err != nil {
		t.Fatal(err)
	}
	s.activeRevision = "rev_test"
	return s, key
}

func TestInferenceSlowBodyDeadline(t *testing.T) {
	for _, framing := range []string{"Content-Length: 100\r\n\r\n{", "Transfer-Encoding: chunked\r\n\r\n1\r\n{\r\n"} {
		t.Run(strings.Split(framing, ":")[0], func(t *testing.T) {
			var calls atomic.Int32
			s, key := deadlinePlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
			s.cfg.RequestTimeout = 60 * time.Millisecond
			done := make(chan struct{})
			h := s.Routes()
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { defer close(done); h.ServeHTTP(w, r) }))
			defer gateway.Close()
			conn, err := net.Dial("tcp", strings.TrimPrefix(gateway.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err = fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\n%s", key, framing); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				conn.Close()
				t.Fatal("slow request body remained blocked beyond deadline")
			}
			conn.SetReadDeadline(time.Now().Add(time.Second))
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 408 || !strings.Contains(string(b), "Core was not called") || calls.Load() != 0 {
				t.Fatal(res.StatusCode, string(b), err, calls.Load())
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if len(s.inflight) != 0 {
				t.Fatal("body timeout leaked capacity")
			}
		})
	}
}

type deadlineTransport struct {
	base      http.RoundTripper
	deadlines chan time.Time
}

func (t deadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	d, _ := r.Context().Deadline()
	t.deadlines <- d
	return t.base.RoundTrip(r)
}

func TestInferenceDeadlineIncludesUploadAndCancelsCore(t *testing.T) {
	canceled := make(chan struct{})
	var calls atomic.Int32
	s, key := deadlinePlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
		close(canceled)
	}))
	s.cfg.RequestTimeout = 350 * time.Millisecond
	deadlines := make(chan time.Time, 1)
	s.streamClient.Transport = deadlineTransport{s.streamClient.Transport, deadlines}
	entered := make(chan time.Time, 1)
	h := s.Routes()
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { entered <- time.Now(); h.ServeHTTP(w, r) }))
	defer gateway.Close()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	start := make(chan time.Time, 1)
	go func() {
		at := <-entered
		start <- at
		writer.Write([]byte(`{"model":`))
		timer := time.NewTimer(120 * time.Millisecond)
		defer timer.Stop()
		<-timer.C
		writer.Write([]byte(`"service","messages":[]}`))
		writer.Close()
	}()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/responses", reader)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 2 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	delta := (<-deadlines).Sub(<-start)
	if delta > s.cfg.RequestTimeout+50*time.Millisecond || delta < s.cfg.RequestTimeout || res.StatusCode != 504 {
		t.Fatal("deadline reset after upload", delta, res.StatusCode)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("Core deadline cancellation not propagated")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if calls.Load() != 1 || len(s.inflight) != 0 {
		t.Fatal("retry or capacity leak", calls.Load(), s.inflight)
	}
}

func TestInferenceDeadlineClearedForKeepAlive(t *testing.T) {
	s, key := deadlinePlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		writeJSON(w, 200, map[string]any{"ok": true})
	}))
	s.cfg.RequestTimeout = 80 * time.Millisecond
	gateway := httptest.NewServer(s.Routes())
	defer gateway.Close()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	for i := 0; i < 2; i++ {
		var reused bool
		req, _ := http.NewRequest("POST", gateway.URL+"/v1/chat/completions", strings.NewReader(`{"model":"service"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}))
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || (i == 1 && !reused) {
			t.Fatal("stale per-request deadline broke keep-alive", res.StatusCode, reused)
		}
		if i == 0 {
			time.Sleep(120 * time.Millisecond)
		}
	}
}

func TestInferenceBodyValidationDoesNotCallCore(t *testing.T) {
	var calls atomic.Int32
	s, key := deadlinePlatform(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	for _, tc := range []struct {
		body   string
		status int
	}{{`{} {}`, 400}, {`[1]`, 400}, {`{"model":"service","input":"` + strings.Repeat("x", 4<<20) + `"}`, 413}} {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		s.Routes().ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid body dispatched")
	}
}
