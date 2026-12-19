// Команда server запускает веб-чат с агентом: http://localhost:8088 (адрес задает HTTP_ADDR).
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"service-desk-agent/internal/app"
	"service-desk-agent/internal/web"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	a, err := app.New(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err := a.Close(); err != nil {
			log.Print(err)
		}
	}()

	cfg := web.Config{Agent: a.Agent, Scorer: a.Langfuse}
	// Ссылки на трейсы — приятный бонус: без ID проекта чат работает и без них.
	if projectID, err := a.Langfuse.ProjectID(ctx); err != nil {
		log.Printf("langfuse project id: %v (ссылок на трейсы не будет)", err)
	} else {
		cfg.TraceURL = func(id string) string { return a.Langfuse.TraceURL(projectID, id) }
		cfg.SessionURL = func(id string) string { return a.Langfuse.SessionURL(projectID, id) }
	}
	handler, err := web.New(cfg)
	if err != nil {
		return err
	}
	defer handler.Wait()

	srv := &http.Server{
		Addr:              a.Config.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// Ответ агента на локальной модели занимает до минуты.
		WriteTimeout: 4 * time.Minute,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("веб-чат: http://localhost%s", a.Config.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
