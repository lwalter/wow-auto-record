package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/adrg/xdg"
	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"
)

type config struct {
	ObsWsHost           string       `yaml:"obs_websocket_host"`
	ObsWsPass           string       `yaml:"obs_websocket_password"`
	RecordingPath       string       `yaml:"recording_path"`
	WowInstallPath      string       `yaml:"wow_install_path"`
	EnabledDifficulties []Difficulty `yaml:"enabled_difficulties"`
	LogLevel            slog.Level   `yaml:"log_level"`
}

func (c *config) MarshalYAML() (any, error) {
	out := map[string]any{}

	if c.ObsWsHost != "" {
		out["obs_websocket_host"] = c.ObsWsHost
	} else {
		out["obs_websocket_host"] = ""
	}
	if c.ObsWsPass != "" {
		out["obs_websocket_password"] = c.ObsWsPass
	} else {
		out["obs_websocket_password"] = ""
	}
	if c.WowInstallPath != "" {
		out["wow_install_path"] = c.WowInstallPath
	} else {
		out["wow_install_path"] = ""
	}
	if c.RecordingPath != "" {
		out["recording_path"] = c.RecordingPath
	} else {
		out["recording_path"] = ""
	}

	difficulties := []string{}
	for _, difficulty := range c.EnabledDifficulties {
		switch difficulty {
		case RetailNormal, ClassicNormal10, ClassicNormal25:
			difficulties = append(difficulties, "normal")
		case RetailHeroic, ClassicHeroic10, ClassicHeroic25:
			difficulties = append(difficulties, "heroic")
		case RetailMythic, RetailFlexMythic:
			difficulties = append(difficulties, "mythic")
		case RetailLFR:
			difficulties = append(difficulties, "lfr")
		}
	}
	out["enabled_difficulties"] = difficulties

	out["log_level"] = strings.ToLower(c.LogLevel.String())

	return out, nil
}

func (c *config) UnmarshalYAML(unmarshal func(any) error) error {
	var config map[string]any

	if err := unmarshal(&config); err != nil {
		return err
	}

	host, ok := config["obs_websocket_host"]
	if !ok {
		return errors.New("missing obs_websocket_host")
	}
	c.ObsWsHost = host.(string)

	pass, ok := config["obs_websocket_password"]
	if !ok {
		return errors.New("missing obs_websocket_password")
	}
	c.ObsWsPass = pass.(string)

	wowInstallPath, ok := config["wow_install_path"]
	if !ok {
		return errors.New("missing wow_install_path")
	}
	c.WowInstallPath = wowInstallPath.(string)

	installDirInfo, err := os.Stat(c.WowInstallPath)
	if err != nil {
		return err
	} else {
		if !installDirInfo.IsDir() {
			return errors.New("recording_path is not a directory")
		}
	}

	recordingPath, ok := config["recording_path"]
	if !ok {
		return errors.New("missing recording_path")
	}
	c.RecordingPath = recordingPath.(string)

	info, err := os.Stat(c.RecordingPath)
	if err != nil {
		if os.IsNotExist(err) {
			os.MkdirAll(c.RecordingPath, 0o750)
		} else {
			return err
		}
	} else {
		if !info.IsDir() {
			return errors.New("recording_path is not a directory")
		}
	}

	enabled := []Difficulty{}
	difficulties, _ := config["enabled_difficulties"]
	switch diffs := difficulties.(type) {
	case []any:
		for _, difficulty := range diffs {
			switch strings.ToLower(difficulty.(string)) {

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
				enabled = append(enabled, RetailMythic, RetailFlexMythic)
			case "lfr":
				enabled = append(enabled, RetailLFR)
			default:
				return fmt.Errorf("unknown difficulty %s", difficulty)
			}
		}
	default:
		return errors.New("unknown type for enabled_difficulties")
	}

	if len(enabled) == 0 {
		return errors.New("no valid difficulties enabled")
	}
	c.EnabledDifficulties = enabled

	var level slog.Level
	logLevel, ok := config["log_level"]
	if !ok {
		return errors.New("missing log_level")
	}

	levelStr := logLevel.(string)
	err = level.UnmarshalText([]byte(levelStr))
	if err != nil {
		return fmt.Errorf("could not unmarshal log_level: %s", levelStr)
	}

	c.LogLevel = level

	return nil
}

func loadConfig() *config {
	configPath, err := xdg.ConfigFile("wow-auto-record/config.yaml")
	if err != nil {
		slog.Error("couldn't resolve config path", "err", err.Error())
		os.Exit(1)
	}

	var appConfig config
	contents, err := os.ReadFile(configPath)
	if err != nil {
		defaultConfig := config{
			ObsWsHost:           "localhost:4455",
			ObsWsPass:           "",
			WowInstallPath:      "",
			RecordingPath:       "",
			LogLevel:            slog.LevelInfo,
			EnabledDifficulties: []Difficulty{RetailNormal},
		}
		out, err := yaml.Marshal(&defaultConfig)
		if err != nil {
			slog.Error("couldn't marshal default config", "err", err.Error())
			os.Exit(1)
		}

		err = os.WriteFile(filepath.Join(xdg.ConfigHome, "wow-auto-record/config.yaml"), out, 0o644)
		if err != nil {
			slog.Error("couldn't write default config", "err", err.Error())
			os.Exit(1)
		}

		slog.Info("wrote default config, edit it and restart", "path", configPath)
		os.Exit(0)
	}

	err = yaml.Unmarshal(contents, &appConfig)
	if err != nil {
		slog.Error("couldn't parse config file", "err", err.Error())
		os.Exit(1)
	}

	return &appConfig
}

func (c *config) DumpState() string {
	return fmt.Sprintf("Config \n* ObsWsHost: %s\n* RecordingPath: %s\n* WoWInstallPath: %s\nEnabledDifficulties: %v\n* LogLevel: %s", c.ObsWsHost, c.RecordingPath, c.WowInstallPath, c.EnabledDifficulties, c.LogLevel)
}

func setupLogger(w io.Writer, level slog.Level) {
	slog.SetDefault(slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})))
}

func main() {
	config := loadConfig()

	// There may be a better way to do this...
	if len(os.Args) > 1 && os.Args[1] == "tui" {
		logPath, err := xdg.StateFile("wow-auto-record/tui.log")
		if err != nil {
			fmt.Fprintln(os.Stderr, "tui:", err)
			os.Exit(1)
		}
		logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "tui:", err)
			os.Exit(1)
		}
		defer logFile.Close()
		setupLogger(logFile, config.LogLevel)

		if err := runTUI(config.RecordingPath); err != nil {
			fmt.Fprintln(os.Stderr, "tui:", err)
			os.Exit(1)
		}
		return
	}

	setupLogger(os.Stdout, config.LogLevel)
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
					slog.Info(config.DumpState())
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
