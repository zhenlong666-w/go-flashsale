package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

func testListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func awaitServerTest[T any](t *testing.T, ch <-chan T, operation string) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for %s", operation)
		var zero T
		return zero
	}
}

func TestServerBindFailureDoesNotStartWorkers(t *testing.T) {
	occupied := testListener(t)
	started := false
	err := runServer(t.Context(), &http.Server{Addr: occupied.Addr().String()}, time.Second,
		func(context.Context) { started = true })
	var bindErr *net.OpError
	if !errors.As(err, &bindErr) || bindErr.Op != "listen" || started {
		t.Fatalf("bind failure: err=%v worker started=%t", err, started)
	}
}

func TestServerShutdownDrainsInFlight(t *testing.T) {
	ln := testListener(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	draining, entered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	workerEntered, workerCancelled, workerRelease, workerExited := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseHandler := sync.OnceFunc(func() { close(release) })
	releaseWorker := sync.OnceFunc(func() { close(workerRelease) })
	defer releaseWorker()
	defer releaseHandler()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			if r.Context().Err() == nil {
				_, _ = io.WriteString(w, "finished")
			}
		case <-r.Context().Done():
		}
	})}
	srv.RegisterOnShutdown(func() { close(draining) })
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(ctx, srv, ln, 3*time.Second, func(ctx context.Context) {
			defer close(workerExited)
			close(workerEntered)
			<-ctx.Done()
			close(workerCancelled)
			<-workerRelease
		})
	}()
	type response struct {
		status int
		body   string
		err    error
	}
	request := make(chan response, 1)
	go func() {
		client := &http.Client{Timeout: 4 * time.Second}
		resp, err := client.Get("http://" + ln.Addr().String())
		if err != nil {
			request <- response{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		request <- response{status: resp.StatusCode, body: string(body), err: err}
	}()
	awaitServerTest(t, entered, "request entering handler")
	awaitServerTest(t, workerEntered, "worker start")
	stop()
	awaitServerTest(t, draining, "listener draining")
	awaitServerTest(t, workerCancelled, "worker cancellation")
	releaseHandler()
	got := awaitServerTest(t, request, "in-flight response")
	if got.err != nil || got.status != http.StatusOK || got.body != "finished" {
		t.Fatalf("in-flight request interrupted: %+v", got)
	}
	select {
	case err := <-done:
		t.Fatalf("server returned before its worker exited: %v", err)
	default:
	}
	releaseWorker()
	if err := awaitServerTest(t, done, "server exit"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-workerExited:
	default:
		t.Fatal("worker had not exited when server returned")
	}
}

func TestServerShutdownDeadlineCancelsAndCloses(t *testing.T) {
	ln := testListener(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(release)
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(cancelled)
		<-release // simulate an unresponsive handler until the socket has been checked
	})}
	done, request := make(chan error, 1), make(chan error, 1)
	go func() { done <- serveHTTP(ctx, srv, ln, 75*time.Millisecond) }()
	go func() {
		client := &http.Client{Timeout: 4 * time.Second}
		resp, err := client.Get("http://" + ln.Addr().String())
		if resp != nil {
			_ = resp.Body.Close()
		}
		request <- err
	}()
	awaitServerTest(t, entered, "request entering handler")
	stop()
	if err := awaitServerTest(t, done, "forced shutdown"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("forced shutdown should report deadline: %v", err)
	}
	awaitServerTest(t, cancelled, "request context cancellation")
	if err := awaitServerTest(t, request, "client disconnect"); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected immediate socket close, got %v", err)
	}
}
