package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

func runServer(ctx context.Context, srv *http.Server, grace time.Duration, jobs ...func(context.Context)) error {
	var listen net.ListenConfig
	listener, err := listen.Listen(ctx, "tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", srv.Addr, err)
	}
	return serveHTTP(ctx, srv, listener, grace, jobs...)
}

func serveHTTP(ctx context.Context, srv *http.Server, listener net.Listener, grace time.Duration, jobs ...func(context.Context)) error {
	defer listener.Close()
	if ctx.Err() != nil {
		return nil
	}

	// Cancelling the process should stop the workers immediately, but must
	// not interrupt an HTTP transaction that can finish within the grace period.
	requests, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()
	srv.BaseContext = func(net.Listener) context.Context { return requests }

	workerCtx, cancelWorkers := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		cancelWorkers()
		workers.Wait()
	}()
	for _, job := range jobs {
		workers.Go(func() { job(workerCtx) })
	}

	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	slog.Info("listening", "addr", listener.Addr().String())
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		cancelRequests()
		return errors.Join(err, srv.Close())
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), grace)
		err := srv.Shutdown(deadline)
		cancel()
		if err != nil {
			cancelRequests()
			err = errors.Join(err, srv.Close())
		}
		<-done
		return err
	}
}
