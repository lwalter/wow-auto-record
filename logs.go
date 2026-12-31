package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/mitchellh/go-ps"
)

var (
	ErrWoWNotRunning       = errors.New("wow client is not running")
	ErrIncompatibleLogLine = errors.New("log line is not compatible for struct")
)

type Difficulty int

const (
	EncounterStart   = "ENCOUNTER_START"
	EncounterEnd     = "ENCOUNTER_END"
	ClassicNormal10  = 3
	ClassicNormal25  = 4
	ClassicHeroic10  = 5
	ClassicHeroic25  = 6
	RetailNormal     = 14
	RetailHeroic     = 15
	RetailMythic     = 16
	RetailLFR        = 17
	RetailFlexMythic = 233
)

var difficultyGroups = map[Difficulty]string{
	ClassicNormal10:  "Normal",
	ClassicNormal25:  "Normal",
	ClassicHeroic10:  "Heroic",
	ClassicHeroic25:  "Heroic",
	RetailNormal:     "Normal",
	RetailHeroic:     "Heroic",
	RetailMythic:     "Mythic",
	RetailLFR:        "LFR",
	RetailFlexMythic: "Mythic",
}

func (d Difficulty) String() string {
	if group, ok := difficultyGroups[d]; ok {
		return group
	}

	return fmt.Sprintf("Unknown (%d)", int(d))
}

type Logline struct {
	timestamp  time.Time
	boss       string
	action     string
	difficulty Difficulty
}

type LogWatcher struct {
	basepath            string
	logpath             string
	RecordRequestChan   chan RecordRequestEvent
	start               *time.Time
	enabledDifficulties []Difficulty
	logfileOffset       int64
	currlog             string
	mu                  sync.Mutex
	logsizes            map[string]int64
}

// normalizeTZOffset pads a single-digit timezone hour to two digits so Go's
// time.Parse accepts it. e.g. "18:42:48.985-7" → "18:42:48.985-07".
func normalizeTZOffset(s string) string {
	dot := strings.LastIndex(s, ".")
	if dot < 0 {
		return s
	}
	for i := dot + 1; i < len(s); i++ {
		if s[i] == '+' || s[i] == '-' {
			if len(s)-i == 2 { // sign + exactly 1 digit
				return s[:i+1] + "0" + s[i+1:]
			}
			return s
		}
	}
	return s
}

func NewLogline(log string) (*Logline, error) {
	if !strings.Contains(log, EncounterStart) && !strings.Contains(log, EncounterEnd) {
		return nil, ErrIncompatibleLogLine
	}
	parts := strings.Split(log, "  ")
	if len(parts) < 2 {
		return nil, ErrIncompatibleLogLine
	}

	timestampStr := normalizeTZOffset(parts[0])
	layouts := []string{
		"1/2/2006 15:04:05.999999999-07",
		"1/2/2006 15:04:05.999999999",
	}
	var t *time.Time
	for _, layout := range layouts {
		parsed, err := time.Parse(layout, timestampStr)
		if err != nil {
			continue
		}
		t = &parsed
		break
	}

	if t == nil {
		return nil, fmt.Errorf("could not parse timestamp from log: %s", log)
	}

	logline := &Logline{timestamp: *t}

	parts = strings.Split(parts[1], "\"")
	logline.boss = parts[1]
	actionParts := strings.Split(parts[0], ",")
	logline.action = actionParts[0]
	difficultyParts := strings.Split(parts[2], ",")
	difficulty, err := strconv.Atoi(difficultyParts[1])
	if err != nil {
		return nil, err
	}
	logline.difficulty = Difficulty(difficulty)

	return logline, nil
}

func NewLogWatcher(path string, enabledDifficulties []Difficulty) *LogWatcher {
	return &LogWatcher{
		RecordRequestChan:   make(chan RecordRequestEvent, 8), // buffered so a slow OBS call doesn't hold up log reading
		enabledDifficulties: enabledDifficulties,
		basepath:            path,
		logpath:             "",
		start:               nil,
		logsizes:            make(map[string]int64),
	}
}

func (t *LogWatcher) IsEnabledDifficulty(difficulty Difficulty) bool {
	return slices.Contains(t.enabledDifficulties, difficulty)
}

func (t *LogWatcher) DumpState() string {
	base := t.GetBaseLogPath()
	lp := t.GetLogPath()
	dump := fmt.Sprintf("LogWatcher\n* Basepath: %s\n* Logpath: %s", base, lp)

	dump = fmt.Sprintf("%s\n* Enabled difficulties: %d", dump, t.enabledDifficulties)

	start := t.GetWoWClientStartTime()
	if start == nil {
		dump = fmt.Sprintf("%s\n* Client start time: nil", dump)
	} else {
		dump = fmt.Sprintf("%s\n* Client start time: %s", dump, *start)
	}
	table := t.DumpTable()

	if table == "" {
		dump = fmt.Sprintf("%s\n* Log table: nil", dump)
	} else {
		dump = fmt.Sprintf("%s\n* Log table: \n%s", dump, table)
	}

	log, off := t.GetCurrLogAndOffset()
	dump = fmt.Sprintf("%s\n* Current logfile and byte offset: %s %d", dump, log, off)

	return dump
}

func (t *LogWatcher) DumpTable() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	contents := ""
	for key, value := range t.logsizes {
		row := fmt.Sprintf("%s = %d\n", key, value)
		contents += row
	}

	return contents
}

func (t *LogWatcher) GetLogSize(path string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()

	filename := filepath.Base(path)

	if value, ok := t.logsizes[filename]; ok {
		return value
	} else {
		return -1
	}
}

func (t *LogWatcher) SetLogSize(path string, size int64) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	_, err := os.Stat(path)
	if err != nil {
		return err
	}

	filename := filepath.Base(path)
	t.logsizes[filename] = size
	return nil
}

func (t *LogWatcher) GetWoWClientStartTime() *time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.start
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

	t.mu.Lock()
	defer t.mu.Unlock()

	if !found {
		t.logpath = ""
		t.start = nil
		return ErrWoWNotRunning
	}

	t.logpath = filepath.Join(t.basepath, flavor, "Logs")

	if t.start == nil {
		now := time.Now()
		t.start = &now
		// Populate cache of log file sizes, that way we can determine
		// initial seek positions
		files, err := os.ReadDir(t.logpath)
		if err != nil {
			return err
		}

		for _, file := range files {
			if file.IsDir() {
				continue
			}

			if !strings.Contains(file.Name(), "WoWCombatLog") {
				continue
			}

			fileInfo, err := file.Info()
			if err != nil {
				return err
			}

			t.logsizes[file.Name()] = fileInfo.Size()
		}
	}

	return nil
}

func (t *LogWatcher) GetBaseLogPath() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.basepath
}

func (t *LogWatcher) GetLogPath() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.logpath
}

func (t *LogWatcher) GetCurrLogAndOffset() (string, int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.currlog, t.logfileOffset
}

func (t *LogWatcher) SetCurrLogAndOffset(log string, offset int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	filename := filepath.Base(log)
	t.currlog = filename
	t.logfileOffset = offset
}

func (t *LogWatcher) AddToCurrOffset(amount int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.logfileOffset += amount
}

func (t *LogWatcher) MonitorWoWProcess(ctx context.Context) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			err := t.SetLogPath()
			if err != nil {
				if errors.Is(err, ErrWoWNotRunning) {
					break
				} else {
					slog.Error(err.Error())
					return err
				}
			}

		case <-ctx.Done():
			slog.Debug("shutting down client process monitoring")
			return nil
		}
	}
}

func (t *LogWatcher) Watch(ctx context.Context) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	defer watcher.Close()

	for {
		select {
		case event, ok := <-watcher.Events:
			if !ok {
				return nil
			}

			if !strings.Contains(event.Name, "WoWCombatLog") {
				continue
			}

			if !slices.Contains([]fsnotify.Op{fsnotify.Create, fsnotify.Write}, event.Op) {
				continue
			}

			if event.Op == fsnotify.Create {
				// For new files we can scan from the beginning
				slog.Debug("new file created", "path", event.Name)
				t.SetCurrLogAndOffset(event.Name, 0)
				err := t.SetLogSize(event.Name, 0)
				if err != nil {
					slog.Error("couldn't set initial log size for new file", "file", event.Name, "err", err.Error())
					continue
				}
			} else if event.Op == fsnotify.Write {
				currentLog, _ := t.GetCurrLogAndOffset()
				// In this case its a write to an existing combat log prior to this running
				// so we can use the file size cache to determine where to seek to initially
				if currentLog == "" {
					size := t.GetLogSize(event.Name)

					if size < 0 {
						slog.Error("unknown log file", "file", event.Name)
						continue
					}
					t.SetCurrLogAndOffset(event.Name, size)
				}
			}

			file, err := os.Open(event.Name)
			if err != nil {
				slog.Error("couldn't open file for reading, continuing", "file", event.Name, "err", err.Error())
				continue
			}

			_, currOffset := t.GetCurrLogAndOffset()
			_, err = file.Seek(currOffset, io.SeekStart)
			if err != nil {
				slog.Error("couldn't seek file, closing and continuing", "file", event.Name, "err", err.Error())
				file.Close()
				continue
			}

			// Read lines looking for setinel actions
			reader := bufio.NewReader(file)
			lineNumber := 1
			var totalBytesRead int64
			for {
				lineBytes, err := reader.ReadBytes('\n')
				if err != nil {
					if err != io.EOF {
						slog.Error("error while reading file", "file", event.Name, "err", err.Error())
					}

					// break here to close the file regardless of EOF, might not be recoverable
					break
				}

				totalBytesRead += int64(len(lineBytes))

				line, err := NewLogline(string(lineBytes))
				if err != nil {
					if err == ErrIncompatibleLogLine {
						continue
					} else {
						slog.Error("error while parsing log", "file", event.Name, "err", err.Error())
						break
					}
				}

				switch line.action {
				case EncounterStart:
					if t.IsEnabledDifficulty(line.difficulty) {
						t.send(ctx, RecordRequestEvent{
							eventType:  RecordRequestStart,
							boss:       &line.boss,
							difficulty: &line.difficulty,
							timestamp:  line.timestamp,
						})
					} else {
						slog.Debug("not starting recording, difficulty not enabled", "difficulty", line.difficulty, "enabled", t.enabledDifficulties)
					}
				case EncounterEnd:
					if t.IsEnabledDifficulty(line.difficulty) {
						t.send(ctx, RecordRequestEvent{
							eventType: RecordRequestSave,
							timestamp: line.timestamp,
						})
					} else {
						slog.Debug("not stopping recording, difficulty not enabled", "difficulty", line.difficulty, "enabled", t.enabledDifficulties)
					}
				default:
					slog.Error("unknown action", "action", line.action)
				}

				lineNumber++
			}

			file.Close()
			t.AddToCurrOffset(totalBytesRead)
			err = t.SetLogSize(event.Name, t.logfileOffset)
			if err != nil {
				slog.Error("couldn't set log size", "err", err.Error())
			}

		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			return err
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			watchList := watcher.WatchList()
			if len(watchList) > 1 {
				return fmt.Errorf("watching multiple directories, unrecoverable: %s", strings.Join(watchList, ", "))
			}
			// Nothing is running or we have stopped a WoW client
			if t.GetWoWClientStartTime() == nil {
				// WoW client was likely stopped and we should remove the watchers
				if len(watchList) > 0 {
					slog.Debug("wow client stopped, removing log watcher")
					watcher.Remove(watchList[0])
					t.send(ctx, RecordRequestEvent{
						eventType: RecordRequestStop,
						timestamp: time.Now(),
					})
				}
			} else {
				if len(watchList) < 1 {
					err = watcher.Add(t.GetLogPath())
					if err != nil {
						return err
					}
					slog.Debug("watching log dir", "Logpath", t.GetLogPath())
				} else {
					logpath := t.GetLogPath()
					if watchList[0] != logpath {
						watcher.Remove(watchList[0])
						err = watcher.Add(logpath)
						if err != nil {
							return err
						}

						slog.Debug("changing watcher", "Logpath", t.GetLogPath(), "watchList[0]", watchList[0])
					}
				}
			}
		}
	}
}

// send queues event for the recorder, blocking if the queue is full. If
// ctx is cancelled first, the event is dropped so we don't hand during
// a shutdown.
func (t *LogWatcher) send(ctx context.Context, event RecordRequestEvent) {
	select {
	case t.RecordRequestChan <- event:
	case <-ctx.Done():
	}
}
