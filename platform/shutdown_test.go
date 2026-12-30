package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestShutdownWaitsForActiveResponse(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			w.Write([]byte("complete response"))
		case <-r.Context().Done():
			t.Error("graceful shutdown canceled request before drain deadline")
		}
	}))
	clientDone := make(chan struct{})
	defer func() {
		finish()
		server.Close()
		<-clientDone
	}()
	go func() {
		defer close(clientDone)
		res, err := server.Client().Get(server.URL)
		if err != nil {
			t.Error(err)
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || string(b) != "complete response" {
			t.Error("graceful response truncated", err)
		}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request not started")
	}
	done := make(chan error, 1)
	go func() { done <- shutdownHTTPServer(server.Config, time.Second) }()
	select {
	case err := <-done:
		t.Fatal("shutdown completed before response drained", err)
	case <-time.After(30 * time.Millisecond):
	}
	finish()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not complete")
	}
	<-clientDone
}

func TestShutdownDeadlineCancelsActiveStream(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: started\n\n"))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(canceled)
	}))
	defer server.Close()
	res, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	<-started
	if err := shutdownHTTPServer(server.Config, 30*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("deadline not reported", err)
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("expired shutdown left active connection running")
	}
	_, _ = io.ReadAll(res.Body)
	if calls.Load() != 1 {
		t.Fatal("shutdown replayed request")
	}
}
