package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/sync/errgroup"
)

type config struct {
	ObsWsHost           string
	ObsWsPass           string
	RecordingPath       string
	WowInstallPath      string
	EnabledDifficulties []Difficulty
	LogLevel            slog.Level
}

func loadConfig() *config {
	host := os.Getenv("OBS_WS_HOST")
	if host == "" {
		slog.Error("OBS_WS_HOST must be defined in env vars")
		os.Exit(1)
	}

	pw := os.Getenv("OBS_WS_PASS")

	wowPath := os.Getenv("WOW_INSTALL_PATH")
	if wowPath == "" {
		slog.Error("WOW_INSTALL_PATH must be defined in env vars")
		os.Exit(1)
	}

	recordingPath := os.Getenv("RECORDING_PATH")
	if recordingPath == "" {
		slog.Error("RECORDING_PATH must be defined in env vars")
		os.Exit(1)
	}

	info, err := os.Stat(recordingPath)
	if err != nil {
		if os.IsNotExist(err) {
			os.MkdirAll(recordingPath, 0o750)
		} else {
			slog.Error(err.Error())
			os.Exit(1)
		}
	} else {
		if !info.IsDir() {
			slog.Error("RECORDING_PATH is not a directory")
			os.Exit(1)
		}
	}

	difficulties := os.Getenv("ENABLED_DIFFICULTIES")
	enabled := []Difficulty{
		RetailNormal,
		RetailHeroic,
		RetailMythic,
		RetailLFR,
	}
	if difficulties != "" {
		enabled = []Difficulty{}
		for part := range strings.SplitSeq(difficulties, ",") {
			switch strings.ToLower(part) {

			case "normal":
				enabled = append(enabled, []Difficulty{
					RetailNormal,
					ClassicNormal10,
					ClassicNormal25,
				}...)
			case "heroic":
				enabled = append(enabled, []Difficulty{
					RetailHeroic,
					ClassicHeroic10,
					ClassicHeroic25,
				}...)
			case "mythic":
				enabled = append(enabled, RetailMythic)
			case "lfr":
				enabled = append(enabled, RetailLFR)
			default:
				slog.Error("unknown difficulty", "value", part)

			}
		}
	}

	var level slog.Level
	logLevel := os.Getenv("LOG_LEVEL")
	if logLevel == "" {
		logLevel = "info"
	}
	err = level.UnmarshalText([]byte(logLevel))
	if err != nil {
		slog.Error("could not unmarshal LOG_LEVEL", "LOG_LEVEL", logLevel)
		os.Exit(1)
	}
	return &config{EnabledDifficulties: enabled, ObsWsHost: host, ObsWsPass: pw, WowInstallPath: wowPath, LogLevel: level, RecordingPath: recordingPath}
}

func (c *config) dumpState() string {
	return fmt.Sprintf("Config \n* ObsWsHost: %s\n* RecordingPath: %s\n* WoWInstallPath: %s\nEnabledDifficulties: %v\n* LogLevel: %s", c.ObsWsHost, c.RecordingPath, c.WowInstallPath, c.EnabledDifficulties, c.LogLevel)
}

func main() {
	config := loadConfig()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: config.LogLevel}))
	slog.SetDefault(logger)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	g, ctx := errgroup.WithContext(ctx)

	watcher := NewLogWatcher(ctx, config.WowInstallPath, config.EnabledDifficulties)
	recorder, err := NewRecorder(ctx, watcher.RecordRequestChan, config.ObsWsHost, config.ObsWsPass, config.RecordingPath)
	if err != nil {
		slog.Error("could not create recorder", "err", err.Error())
		os.Exit(1)
	}

	usr := make(chan os.Signal, 1)
	signal.Notify(usr, syscall.SIGUSR1)

	// Handle SIGUSR1 to dump internal state for troubleshooting
	g.Go(func() error {
		for {
			select {
			case sig := <-usr:
				switch sig {
				case syscall.SIGUSR1:
					slog.Info(config.dumpState())
					slog.Info(watcher.DumpState())
					slog.Info(recorder.DumpState())
				default:
					slog.Debug("unknown signal", "signal", sig)
				}
			case <-ctx.Done():
				slog.Debug("shutting down SIGUSR handler")
				return nil
			}
		}
	})

	g.Go(watcher.MonitorWoWProcess)
	g.Go(watcher.Watch)
	g.Go(recorder.MonitorOBS)
	g.Go(recorder.Record)

	slog.Info("running wow-auto-record")

	<-ctx.Done()
	if err := g.Wait(); err == nil {
		slog.Info("stopped wow-auto-record")
	} else {
		slog.Error("couldn't gracefully exit", "err", err.Error())
	}
}
