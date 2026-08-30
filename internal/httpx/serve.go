package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/harish-labs-2103/AI-Costing/internal/config"
)

// Serve runs the HTTP server until ctx is cancelled, then shuts it down
// gracefully within the configured timeout.
//
// Shared by every server binary rather than written per main.go: a shutdown
// sequence duplicated three times is one where the third copy kills in-flight
// requests on deploy and nobody notices for a month.
func Serve(ctx context.Context, cfg config.HTTP, h http.Handler, log *slog.Logger) error {
	srv := &http.Server{
		Addr:         cfg.Addr,
		Handler:      h,
		ReadTimeout:  cfg.ReadTimeout.D(),
		WriteTimeout: cfg.WriteTimeout.D(),
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down", "timeout", cfg.ShutdownTimeout.String())
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout.D())
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return <-errCh
	}
}
