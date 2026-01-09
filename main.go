package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sync/errgroup"
)

type config struct {
	ObsWsHost      string
	ObsWsPass      string
	WowInstallPath string
	LogLevel       slog.Level
}

func loadConfig() *config {
	host := os.Getenv("OBS_WS_HOST")
	if host == "" {
		panic("OBS_WS_HOST must be defined in env vars")
	}

	pw := os.Getenv("OBS_WS_PASS")

	wowPath := os.Getenv("WOW_INSTALL_PATH")
	if wowPath == "" {
		panic("WOW_INSTALL_PATH must be defined in env vars")
	}

	var level slog.Level
	logLevel := os.Getenv("LOG_LEVEL")
	if logLevel == "" {
		logLevel = "info"
	}
	level.UnmarshalText([]byte(logLevel))
	return &config{ObsWsHost: host, ObsWsPass: pw, WowInstallPath: wowPath, LogLevel: level}
}

func main() {
	config := loadConfig()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: config.LogLevel}))
	slog.SetDefault(logger)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	g, ctx := errgroup.WithContext(ctx)

	lw := NewLogWatcher(ctx, config.WowInstallPath)
	recorder, err := NewRecorder(ctx, lw.RecordRequestChan, config.ObsWsHost, config.ObsWsPass)
	if err != nil {
		slog.Error("could not create recorder", "err", err.Error())
		os.Exit(1)
	}

	g.Go(lw.MonitorWoWProcess)
	g.Go(lw.Watch)
	g.Go(recorder.Record)

	slog.Info("running wow-auto-record")

	<-ctx.Done()
	if err := g.Wait(); err == nil {
		slog.Info("stopped wow-auto-record")
	} else {
		slog.Error("couldn't gracefully exit", "err", err.Error())
	}
}
