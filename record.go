package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	obsCheckInterval = time.Second
	obsPollInterval  = 50 * time.Millisecond
	obsTimeout       = 10 * time.Second
	// Kinda gross but an extra three seconds on the recording feels nice
	recordingTail = 3 * time.Second
	// Anything shorter is likely a reset and should be discarded
	minRecordingLength = 3 * time.Second
)

type RecordRequest int

const (
	RecordRequestStart RecordRequest = iota
	RecordRequestSave
	RecordRequestStop
)

type RecordRequestEvent struct {
	eventType  RecordRequest
	boss       *string
	difficulty *Difficulty
	timestamp  time.Time
}

type RecordingMetadata struct {
	Start      time.Time  `json:"start"`
	End        time.Time  `json:"end"`
	Boss       string     `json:"boss"`
	Difficulty Difficulty `json:"difficulty"`
	Recording  string     `json:"recording"`
}

func (rm *RecordingMetadata) FormatStart() string {
	return rm.Start.Local().Format(time.DateTime)
}

func (rm *RecordingMetadata) FormatEnd() string {
	return rm.End.Local().Format(time.DateTime)
}

func (rm *RecordingMetadata) Open() error {
	slog.Debug("opening recording", "path", rm.Recording)
	cmd := exec.Command("xdg-open", rm.Recording)
	err := cmd.Run()
	if err != nil {
		slog.Error("could not open recording", "err", err)
		return err
	}
	slog.Debug("recording done playing", "recording", rm.Recording)
	return nil
}

// RecorderStatus is a snapshot of the recorder
type RecorderStatus struct {
	Connected bool
	Recording bool
	Boss      string
}

func (rs *RecorderStatus) String() string {
	var statusBuilder strings.Builder
	isConnected := "not connected"
	isRecording := "not recording"
	boss := ""
	if rs.Connected {
		isConnected = "connected"
	}
	if rs.Recording {
		isRecording = "recording"
		boss = fmt.Sprintf(": %s", rs.Boss)
	}
	fmt.Fprintf(&statusBuilder, "%s   %s%s", isConnected, isRecording, boss)
	return statusBuilder.String()
}

// Recorder turns encounter events into OBS recordings.
type Recorder struct {
	events        <-chan RecordRequestEvent
	connect       func() (obsClient, error)
	obsHost       string
	recordingPath string

	statusMu sync.RWMutex // guards status
	status   RecorderStatus

	// Only Run and the methods it calls may touch these.
	client obsClient // nil when disconnected
	// nil when not recording. current.End is set once the encounter is over
	// and current.Recording once OBS has been told to stop.
	current *RecordingMetadata
	tail    <-chan time.Time // nil unless waiting out recordingTail
}

func NewRecorder(events <-chan RecordRequestEvent, host, pass, recordingPath string) *Recorder {
	return &Recorder{
		events:        events,
		connect:       func() (obsClient, error) { return connectOBS(host, pass) },
		obsHost:       host,
		recordingPath: recordingPath,
	}
}

// Run handles events until ctx is cancelled, then saves any recording in progress.
func (r *Recorder) Run(ctx context.Context) error {
	health := time.NewTicker(obsCheckInterval)
	defer health.Stop()
	defer func() {
		if r.client != nil {
			r.client.Close()
		}
	}()

	r.checkOBS(ctx)
	for {
		r.publishStatus()

		select {
		case event := <-r.events:
			if err := r.handle(ctx, event); err != nil {
				return err
			}
		case <-r.tail:
			r.finish(ctx)
		case <-health.C:
			r.checkOBS(ctx)
		case <-ctx.Done():
			// ctx is already cancelled, so saving needs its own deadline to save
			// any running recording
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), obsTimeout)
			defer cancel()
			r.endEncounter(time.Now())
			r.finish(saveCtx)
			return nil
		}
	}
}

func (r *Recorder) handle(ctx context.Context, event RecordRequestEvent) error {
	switch event.eventType {
	case RecordRequestStart:
		// The previous encounter is over but not saved yet, so save it now
		if r.current != nil && !r.current.End.IsZero() {
			r.finish(ctx)
		}
		r.start(ctx, event)
	case RecordRequestSave:
		if r.current != nil && r.current.End.IsZero() {
			r.endEncounter(event.timestamp)
			r.tail = time.After(recordingTail)
		}
	case RecordRequestStop:
		r.endEncounter(event.timestamp)
		r.finish(ctx)
	default:
		return fmt.Errorf("unknown event code received: %d", event.eventType)
	}
	return nil
}

func (r *Recorder) start(ctx context.Context, event RecordRequestEvent) {
	if ctx.Err() != nil {
		return
	}
	if r.current != nil {
		slog.Warn("not starting recording, already recording", "boss", *event.boss, "current", r.current.Boss)
		return
	}
	if r.client == nil {
		slog.Error("error starting recording", "err", ErrOBSNotRunning)
		return
	}

	if err := r.client.StartRecording(); err != nil {
		slog.Error("error starting recording", "err", err)
		return
	}
	if err := r.waitForOBS(ctx, true); err != nil {
		slog.Error("error starting recording", "err", err)
		// It may still have started, don't leave it running with nothing to stop it
		if _, err := r.client.StopRecording(); err != nil {
			slog.Debug("could not stop recording after failed start", "err", err)
		}
		return
	}

	r.current = &RecordingMetadata{
		Boss:       *event.boss,
		Start:      event.timestamp,
		Difficulty: *event.difficulty,
	}
	slog.Debug("started recording", "boss", r.current.Boss)
}

// endEncounter notes when the encounter ended, keeping the first time it is given.
func (r *Recorder) endEncounter(end time.Time) {
	if r.current != nil && r.current.End.IsZero() {
		r.current.End = end
	}
}

// finish stops OBS and saves the recording. If OBS can't be stopped, the
// recording stays current and checkOBS tries again.
func (r *Recorder) finish(ctx context.Context) {
	r.tail = nil
	if r.current == nil {
		return
	}
	if r.client == nil {
		slog.Error("error stopping recording", "err", ErrOBSNotRunning)
		return
	}

	if r.current.Recording == "" {
		path, err := r.client.StopRecording()
		if err != nil {
			slog.Error("error stopping recording", "err", err)
			return
		}
		r.current.Recording = path
	}
	if err := r.waitForOBS(ctx, false); err != nil {
		slog.Error("error stopping recording", "err", err)
		return
	}

	rec := r.current
	r.current = nil
	if err := r.storeRecording(rec); err != nil {
		slog.Error("error storing recording", "path", rec.Recording, "err", err)
	}
}

// checkOBS keeps the connection alive and brings our state back in line with OBS's.
func (r *Recorder) checkOBS(ctx context.Context) {
	if r.client == nil {
		client, err := r.connect()
		if err != nil {
			slog.Debug("could not connect to OBS", "err", err)
			return
		}
		r.client = client
		slog.Debug("connected to OBS")
	}

	active, err := r.client.IsRecording()
	if err != nil {
		slog.Warn("lost connection to OBS", "err", err)
		r.client.Close()
		r.client = nil
		return
	}

	switch {
	case r.current == nil:
	case !active && r.current.Recording == "":
		slog.Warn("OBS stopped recording unexpectedly", "boss", r.current.Boss)
		r.current = nil
		r.tail = nil
	case !r.current.End.IsZero() && r.tail == nil:
		// An earlier finish failed
		r.finish(ctx)
	}
}

// waitForOBS blocks until OBS is, or is no longer, recording.
func (r *Recorder) waitForOBS(ctx context.Context, recording bool) error {
	ctx, cancel := context.WithTimeout(ctx, obsTimeout)
	defer cancel()
	poll := time.NewTicker(obsPollInterval)
	defer poll.Stop()

	for {
		active, err := r.client.IsRecording()
		if err != nil {
			return err
		}
		if active == recording {
			return nil
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			return fmt.Errorf("waiting for OBS: %w", ctx.Err())
		}
	}
}

// storeRecording moves a finished recording into the recording directory and
// writes its metadata next to it.
func (r *Recorder) storeRecording(rec *RecordingMetadata) error {
	if rec.End.Sub(rec.Start) < minRecordingLength {
		if err := os.Remove(rec.Recording); err != nil {
			return fmt.Errorf("discarding short recording: %w", err)
		}
		slog.Debug("discarded short recording", "boss", rec.Boss)
		return nil
	}

	newPath := filepath.Join(r.recordingPath, filepath.Base(rec.Recording))
	if err := os.Rename(rec.Recording, newPath); err != nil {
		return err
	}
	slog.Debug("moved file to recording dir", "path", newPath)
	rec.Recording = newPath

	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	metaPath := filepath.Join(r.recordingPath, fmt.Sprintf(".meta_%s.json", rec.Start.Format("2006-01-02_15-04-05")))
	if err := os.WriteFile(metaPath, append(data, '\n'), 0o644); err != nil {
		return err
	}
	slog.Debug("wrote metadata", "path", metaPath)
	return nil
}

func (r *Recorder) publishStatus() {
	status := RecorderStatus{Connected: r.client != nil}
	if r.current != nil {
		status.Recording = true
		status.Boss = r.current.Boss
	}

	r.statusMu.Lock()
	defer r.statusMu.Unlock()
	r.status = status
}

// Status returns the latest snapshot. It is safe to call from any goroutine.
func (r *Recorder) Status() RecorderStatus {
	r.statusMu.RLock()
	defer r.statusMu.RUnlock()
	return r.status
}

func (r *Recorder) DumpState() string {
	status := r.Status()
	return fmt.Sprintf("Recorder\n* OBSHost: %s\n* Connected: %t\n* Is recording: %t\n* Boss: %s", r.obsHost, status.Connected, status.Recording, status.Boss)
}
