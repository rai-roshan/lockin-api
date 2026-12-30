package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// serve handles requests on listener until ctx is cancelled, then stops accepting connections and
// waits up to drain for in-flight requests. Requests that outlast drain are closed and reported as an error.
func serve(ctx context.Context, server *http.Server, listener net.Listener, drain time.Duration) error {
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), drain)
	defer cancel()
	if err := server.Shutdown(drainCtx); err != nil {
		return errors.Join(err, server.Close())
	}
	return nil
}
