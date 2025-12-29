package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/andreykaipov/goobs"
	"golang.org/x/sync/errgroup"
)

type config struct {
	ObsWsHost      string
	ObsWsPass      string
	WowInstallPath string
}

type Recorder struct {
	FileChan chan string
	log      *slog.Logger
	ctx      context.Context
}

type LogWatcher struct {
	log      *slog.Logger
	Logpath  string
	Curr     string
	FileChan chan string
	ctx      context.Context
}

func NewRecorder(ctx context.Context, log *slog.Logger, fileChan chan string) *Recorder {
	return &Recorder{
		FileChan: fileChan,
		ctx:      ctx,
		log:      log,
	}
}

func (r *Recorder) Record() error {
	for {
		select {
		case log := <-r.FileChan:
			r.log.Info("got new log", "log", log)
		case <-r.ctx.Done():
			r.log.Info("shutting down Recorder")
			return nil
		}
	}
}

func NewLogWatcher(ctx context.Context, log *slog.Logger, path string) *LogWatcher {
	return &LogWatcher{
		Logpath:  filepath.Join(fmt.Sprintf("%s/_retail_/Logs/", path)),
		FileChan: make(chan string),
		Curr:     "",
		ctx:      ctx,
		log:      log,
	}
}

func (t *LogWatcher) Watch() error {
	t.log.Info("starting watcher")
	files, err := os.ReadDir(t.Logpath)
	if err != nil {
		// TODO how to handle errors, probably an err channel
		t.log.Error(err.Error())
		return err
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		combatLogs := []os.DirEntry{}
		select {
		case <-ticker.C:
			for _, file := range files {
				if file.IsDir() {
					continue
				} else if !strings.Contains(file.Name(), "WoWCombatLog") {
					continue
				}
				combatLogs = append(combatLogs, file)
			}

			sort.Slice(combatLogs, func(i, j int) bool {
				iInfo, err := combatLogs[i].Info()
				if err != nil {
					t.log.Error(err.Error())
				}

				jInfo, err := combatLogs[j].Info()
				if err != nil {
					t.log.Error(err.Error())
				}

				return iInfo.ModTime().Before(jInfo.ModTime())
			})

			mostRecent := combatLogs[len(combatLogs)-1].Name()
			if t.Curr == "" {
				t.log.Info("setting most recent", "t.curr", mostRecent)
				t.Curr = mostRecent
				t.FileChan <- t.Curr
			} else if t.Curr != mostRecent {
				t.log.Info("setting most recent", "t.curr", mostRecent)
				t.Curr = mostRecent
				t.FileChan <- t.Curr
			}

		case <-t.ctx.Done():
			t.log.Info("shutting down LogWatcher")
			return nil
		}
	}
}

func loadConfig() *config {
	host := os.Getenv("OBS_WS_HOST")
	if host == "" {
		panic("OBS_WS_HOST must be defined in env vars")
	}

	pw := os.Getenv("OBS_WS_PASS")
	if pw == "" {
		panic("OBS_WS_PASS must be defined in env vars")
	}

	wowPath := os.Getenv("WOW_INSTALL_PATH")
	if wowPath == "" {
		panic("WOW_INSTALL_PATH must be defined in env vars")
	}

	return &config{ObsWsHost: host, ObsWsPass: pw, WowInstallPath: wowPath}
}

func startRecord(client *goobs.Client) error {
	_, err := client.Record.StartRecord()
	return err
}

func stopRecord(client *goobs.Client) (string, error) {
	stopResp, err := client.Record.StopRecord()
	if err != nil {
		return "", err
	}

	return stopResp.OutputPath, nil
}

func main() {
	config := loadConfig()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	client, err := goobs.New(config.ObsWsHost, goobs.WithPassword(config.ObsWsPass))
	if err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}

	defer client.Disconnect()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	g, ctx := errgroup.WithContext(ctx)

	lw := NewLogWatcher(ctx, logger, config.WowInstallPath)
	recorder := NewRecorder(ctx, logger, lw.FileChan)
	g.Go(lw.Watch)
	g.Go(recorder.Record)

	<-ctx.Done()
	if err := g.Wait(); err == nil {
		logger.Info("final cleanup")
	} else {
		logger.Error(err.Error())
	}
}
