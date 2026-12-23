package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// startSlowRequest serves a handler that blocks until release is closed and returns once a request is inside it.
func startSlowRequest(t *testing.T, drain time.Duration, release chan struct{}) (addr string, shutdown func(), served chan error, body chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		io.WriteString(w, "done")
	})}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	served = make(chan error, 1)
	go func() { served <- serve(ctx, server, listener, drain) }()
	body = make(chan string, 1)
	addr = listener.Addr().String()
	go func() {
		resp, err := http.Get("http://" + addr)
		if err != nil {
			body <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		body <- string(b)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request never reached the handler")
	}
	return addr, cancel, served, body
}

func wait[T any](t *testing.T, ch chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func TestServeDrainsInFlightRequests(t *testing.T) {
	release := make(chan struct{})
	addr, shutdown, served, body := startSlowRequest(t, 5*time.Second, release)
	shutdown()

	// New connections are refused while the first request is still running.
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("still accepting connections after shutdown began")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-served:
		t.Fatalf("serve returned before the request finished: %v", err)
	default:
	}

	close(release)
	if got := wait(t, body); got != "done" {
		t.Fatalf("in-flight response: %q", got)
	}
	if err := wait(t, served); err != nil {
		t.Fatal(err)
	}
}

func TestServeStopsWaitingAfterDrainTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	_, shutdown, served, _ := startSlowRequest(t, 50*time.Millisecond, release)
	shutdown()
	if err := wait(t, served); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want deadline exceeded", err)
	}
}
