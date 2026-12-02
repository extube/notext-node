// Command migrate applies pending database migrations and exits.
package main

import (
	"log/slog"
	"os"

	"a2ahub/internal/config"
	"a2ahub/internal/db"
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
	logger.Info("migrations up to date", slog.String("db", cfg.DBPath))
}
