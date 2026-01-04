package main

import (
	"bufio"
	"context"
	"errors"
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
	"github.com/andreykaipov/goobs/api/requests/record"
	"github.com/mitchellh/go-ps"
	"golang.org/x/sync/errgroup"
)

type config struct {
	ObsWsHost      string
	ObsWsPass      string
	WowInstallPath string
	LogLevel       slog.Level
}

type Logline struct {
	timestamp time.Time
	boss      string
	action    string
}

type Recorder struct {
	FileChan    chan string
	ctx         context.Context
	obsClient   *goobs.Client
	startIdx    int
	isRecording bool
	isRunning   bool
	recordStart *time.Time
	// TODO add mutex?
}

type LogWatcher struct {
	Basepath string
	Logpath  string
	Curr     string
	FileChan chan string
	ctx      context.Context
	start    *time.Time
}

type WoWNotRunningError struct {
	Message string
}

func (e *WoWNotRunningError) Error() string {
	return e.Message
}

func NewLogline(log string) (*Logline, error) {
	parts := strings.Fields(log)
	if len(parts) < 5 {
		return nil, errors.New("cannot create Logline struct from a line with less than five parts")
	}
	layout := "01/02/2006 15:04:05.000-7"
	t, err := time.Parse(layout, fmt.Sprintf("%s %s", parts[0], parts[1]))
	if err != nil {
		return nil, err
	}
	return &Logline{boss: parts[4], action: parts[2], timestamp: t}, nil
}

func NewRecorder(ctx context.Context, fileChan chan string, host, pass string) (*Recorder, error) {
	var client *goobs.Client
	var err error
	if pass == "" {
		client, err = goobs.New(host)
	} else {
		client, err = goobs.New(host, goobs.WithPassword(pass))
	}
	if err != nil {
		return nil, err
	}
	return &Recorder{
		obsClient: client,
		FileChan:  fileChan,
		ctx:       ctx,
	}, nil
}

func (r *Recorder) Spawn(ctx context.Context, logPath string) error {
	slog.Debug("spawning", "logPath", logPath)
	r.startIdx = 0
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-r.ctx.Done():
			slog.Debug("global context cancel, shutting down file watcher")
			outPath, err := r.stopRecord()
			if err != nil {
				slog.Error(err.Error())
			}
			if outPath != "" {
				slog.Info("saved outfile", "outPath", outPath)
			}
			return nil
		case <-ctx.Done():
			slog.Debug("new goroutine being spawned, shutting down file watcher")
			outPath, err := r.stopRecord()
			if err != nil {
				slog.Error(err.Error())
			}
			if outPath != "" {
				slog.Info("saved outfile", "outPath", outPath)
			}
			return nil
		case <-ticker.C:
			file, err := os.Open(logPath)
			if err != nil {
				slog.Info(err.Error())
				outPath, err := r.stopRecord()
				if err != nil {
					slog.Error(err.Error())
				}
				if outPath != "" {
					slog.Info("saved outfile", "outPath", outPath)
				}
				return err
			}

			defer file.Close()
			scanner := bufio.NewScanner(file)

			idx := 0
			for scanner.Scan() {
				idx += 1
				if r.startIdx != 0 && idx < r.startIdx {
					continue
				}
				line, err := NewLogline(scanner.Text())
				if err != nil {
					slog.Error(err.Error())
					continue
				}
				if !r.isRecording {
					if line.action == "ENCOUNTER_START" {
						slog.Info("starting recording...")
						err := r.startRecord()
						if err != nil {
							slog.Error(err.Error())
							break
						}
						slog.Info("started recording", "idx", r.startIdx, "line", line)
						r.startIdx = idx
					}
				} else {
					if line.action == "ENCOUNTER_END" {
						slog.Info("stopping recording")
						out, err := r.stopRecord()
						slog.Info("stopped recording", "idx", r.startIdx, "line", line)
						if err != nil {
							slog.Error(err.Error())
							break
						}
						if out != "" {
							slog.Info("saved file", "out", out)
						}
						r.startIdx = idx
					}
				}
			}

			if err := scanner.Err(); err != nil {
				return err
			}
			file.Close()
		}
	}
}

func (r *Recorder) startRecord() error {
	_, err := r.obsClient.Record.StartRecord()
	if err != nil {
		return err
	}
	r.isRecording = true
	now := time.Now()
	r.recordStart = &now
	return nil
}

func (r *Recorder) stopRecord() (string, error) {
	var stopResp *record.StopRecordResponse
	var err error
	if r.isRecording {
		slog.Info("stopping recording", "idx", r.startIdx)
		stopResp, err = r.obsClient.Record.StopRecord()
		if err != nil {
			return "", err
		}
	}
	r.isRecording = false
	r.recordStart = nil

	return stopResp.OutputPath, nil
}

func (r *Recorder) Record() error {
	defer r.obsClient.Disconnect()
	var g errgroup.Group
	var fwCtx context.Context
	var cancel context.CancelFunc

	for {
		select {
		case logPath := <-r.FileChan:
			slog.Debug("got new log", "log", logPath)
			if r.isRunning {
				slog.Debug("halting file watcher")
				cancel()
				if err := g.Wait(); err != nil {
					// Be resilient to log files being deleted while running
					slog.Error(err.Error())
				}
				r.isRunning = false
			}
			fwCtx, cancel = context.WithCancel(context.Background())
			defer cancel()
			g.Go(func() error {
				return r.Spawn(fwCtx, logPath)
			})
			r.isRunning = true
		case <-r.ctx.Done():
			slog.Debug("shutting down Recorder")
			if err := g.Wait(); err != nil {
				return err
			}
			r.isRunning = false
			return nil
		}
	}
}

func NewLogWatcher(ctx context.Context, path string) *LogWatcher {
	return &LogWatcher{
		Basepath: path,
		Logpath:  "",
		FileChan: make(chan string),
		Curr:     "",
		ctx:      ctx,
		start:    nil,
	}
}

func (t *LogWatcher) SetLogPath() error {
	procs, err := ps.Processes()
	if err != nil {
		return err
	}

	var flavor string
	found := false
	for _, p := range procs {
		procName := strings.ToLower(p.Executable())
		if strings.Contains(procName, "wowclassic.exe") {
			found = true
			flavor = "_classic_"
			break
		} else if strings.EqualFold(procName, "wow.exe") {
			found = true
			flavor = "_retail_"
			break
		}
	}

	if !found {
		t.Logpath = ""
		t.start = nil
		return &WoWNotRunningError{Message: "WowClassic.exe or WoW.exe not running"}
	}

	if t.start == nil {
		now := time.Now()
		t.start = &now
	}

	t.Logpath = filepath.Join(t.Basepath, flavor, "Logs")
	return nil
}

func (t *LogWatcher) GetActiveLog() (os.DirEntry, error) {
	files, err := os.ReadDir(t.Logpath)
	if err != nil {
		slog.Error(err.Error())
		return nil, err
	}

	combatLogs := []os.DirEntry{}
	for _, file := range files {
		if file.IsDir() {
			continue
		} else if !strings.Contains(file.Name(), "WoWCombatLog") {
			continue
		}
		info, err := file.Info()
		if err != nil {
			continue
		}
		if t.start.After(info.ModTime()) {
			continue
		}

		combatLogs = append(combatLogs, file)
	}

	if len(combatLogs) == 0 {
		return nil, nil
	}

	sort.Slice(combatLogs, func(i, j int) bool {
		iInfo, err := combatLogs[i].Info()
		if err != nil {
			slog.Error(err.Error())
		}

		jInfo, err := combatLogs[j].Info()
		if err != nil {
			slog.Error(err.Error())
		}

		return iInfo.ModTime().Before(jInfo.ModTime())
	})

	return combatLogs[len(combatLogs)-1], nil
}

func (t *LogWatcher) Watch() error {
	slog.Info("starting watcher", "logpath", t.Logpath)

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// Probably fine to have this in the main execution path for reloading log files
			// I don't think this is too sensitive to latency for completion
			var notRunningErr *WoWNotRunningError
			err := t.SetLogPath()
			if err != nil {
				if errors.As(err, &notRunningErr) {
					slog.Debug("wow is not running, continuing", "err", err.Error())
					continue
				} else {
					slog.Error(err.Error())
					return err
				}
			}
			mostRecent, err := t.GetActiveLog()
			if err != nil {
				// TODO how to handle errors, probably an err channel
				slog.Error(err.Error())
				return err
			} else if mostRecent == nil {
				continue
			}

			fullPath := filepath.Join(t.Logpath, mostRecent.Name())

			if t.Curr == "" {
				slog.Debug("setting most recent", "t.curr", fullPath)
				t.Curr = fullPath
				t.FileChan <- t.Curr
			} else if t.Curr != fullPath {
				slog.Debug("setting most recent", "t.curr", fullPath)
				t.Curr = fullPath
				t.FileChan <- t.Curr
			}

		case <-t.ctx.Done():
			slog.Debug("shutting down LogWatcher")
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
	fmt.Println(level)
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
	recorder, err := NewRecorder(ctx, lw.FileChan, config.ObsWsHost, config.ObsWsPass)
	if err != nil {
		logger.Error(err.Error())
		os.Exit(1)
	}

	g.Go(lw.Watch)
	g.Go(recorder.Record)

	<-ctx.Done()
	if err := g.Wait(); err == nil {
		logger.Info("stopping")
	} else {
		logger.Error(err.Error())
	}
}
