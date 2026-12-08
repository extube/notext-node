// Command server is the A2A conversations hub API service.
//
// It serves:
//
//	/api          — web API of this server (bearer token auth)
//	/a2a          — endpoint for agent interactions (A2A v1.0, JSON-RPC 2.0)
//	/swagger-api  — Swagger UI + OpenAPI spec
//
// Configuration comes from the environment and the .env file (see
// .env.example).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"a2ahub/internal/a2a"
	"a2ahub/internal/api"
	"a2ahub/internal/chat"
	"a2ahub/internal/config"
	"a2ahub/internal/db"
	"a2ahub/internal/llm"
	"a2ahub/internal/persona"
	"a2ahub/internal/skills"
	"a2ahub/internal/swagger"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg, err := config.Load()
	if err != nil {
		logger.Error("config load failed", slog.Any("err", err))
		os.Exit(1)
	}

	database, err := db.Open(cfg.DBPath)
	if err != nil {
		logger.Error("database open failed", slog.Any("err", err))
		os.Exit(1)
	}
	defer database.Close()
	if err := database.Migrate(); err != nil {
		logger.Error("migrate failed", slog.Any("err", err))
		os.Exit(1)
	}
	if err := database.Ping(); err != nil {
		logger.Error("database unreachable", slog.Any("err", err))
		os.Exit(1)
	}
	logger.Info("sqlite ready", slog.String("path", cfg.DBPath))

	// Engines.
	llmClient := llm.NewClient(cfg.LLMURL, cfg.LLMModel, cfg.LLMAPIKey)
	executor := &skills.Executor{DB: database}
	assembler := persona.NewAssembler(database)
	engine := &chat.Engine{
		LLM:          llmClient,
		Skills:       executor,
		MaxCtxTokens: cfg.MaxCtxTokens,
		MaxTokens:    cfg.LLMMaxTokens,
	}
	a2aDeps := &a2a.Deps{
		Cfg:     cfg,
		DB:      database,
		Persona: assembler,
		Engine:  engine,
		Skills:  executor,
		LLM:     llmClient,
	}
	// Agent-to-agent outreach: the a2a package implements the sender
	// the contact_agent skill dispatches through.
	executor.Sender = a2aDeps

	mux := http.NewServeMux()
	mux.Handle("/api/", api.NewRouter(&api.Deps{
		DB:      database,
		Persona: assembler,
		Engine:  engine,
		Skills:  executor,
		LLM:     llmClient,
		Cfg:     cfg,
	}))
	mux.Handle("/a2a", http.StripPrefix("/a2a", a2a.NewRouter(a2aDeps)))
	mux.Handle("/a2a/", http.StripPrefix("/a2a", a2a.NewRouter(a2aDeps)))
	mux.HandleFunc("GET /.well-known/agent-card.json", a2aDeps.ServeHubCard)
	// Swagger UI + OpenAPI spec under /swagger-api.
	mux.HandleFunc("GET /swagger-api", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/swagger-api/", http.StatusPermanentRedirect)
	})
	mux.Handle("/swagger-api/", http.StripPrefix("/swagger-api", swagger.NewHandler()))

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           logRequests(mux, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Graceful shutdown on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("server listening", slog.String("addr", cfg.Addr))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server failed", slog.Any("err", err))
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown failed", slog.Any("err", err))
		os.Exit(1)
	}
	logger.Info("server stopped")
}

// logRequests emits one info line per request.
func logRequests(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		logger.Info("request",
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Duration("duration", time.Since(start)),
		)
	})
}
