package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/andreykaipov/goobs"
	"github.com/andreykaipov/goobs/api/requests/record"
)

var (
	ErrAlreadyInDesiredRecordingState = errors.New("OBS is already in the desired state")
	ErrNoOutputPathReturned           = errors.New("OBS did not return an output path")
	ErrOBSNotRunning                  = errors.New("OBS is not running")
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

func (rm *RecordingMetadata) String() string {
	return fmt.Sprintf("%s - %d - %s", rm.Boss, rm.Difficulty, rm.Start.Local().Format(time.DateTime))
}

type Recorder struct {
	RecordRequestChan chan RecordRequestEvent
	ctx               context.Context
	obsClient         *goobs.Client
	obsHost           string
	obsPass           string
	isRecording       bool
	recordingPath     string
	currRecording     *RecordingMetadata
	mu                sync.Mutex
}

func NewRecorder(ctx context.Context, recordRequestChan chan RecordRequestEvent, host, pass, recordingPath string) (*Recorder, error) {
	return &Recorder{
		obsClient:         nil,
		obsHost:           host,
		obsPass:           pass,
		RecordRequestChan: recordRequestChan,
		recordingPath:     recordingPath,
		ctx:               ctx,
	}, nil
}

func (r *Recorder) MonitorOBS() error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if !r.isOBSRunning() {
				err := r.initOBS()
				if err != nil {
					slog.Debug("could not initialize an OBS client", "err", err.Error())
				}

			}
		case <-r.ctx.Done():
			slog.Debug("shutting down OBS client monitoring")
			return nil
		}
	}
}

func (r *Recorder) isOBSRunning() bool {
	if r.obsClient == nil {
		return false
	}

	_, err := r.obsClient.General.GetVersion()
	return err == nil
}

func (r *Recorder) initOBS() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var opts []goobs.Option
	if r.obsPass != "" {
		opts = append(opts, goobs.WithPassword(r.obsPass))
	}
	client, err := goobs.New(r.obsHost, opts...)
	if err != nil {
		r.obsClient = nil
		return err
	}

	r.obsClient = client
	slog.Debug("successfully initialized OBS client")
	return nil
}

func (r *Recorder) DumpState() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("Recorder\n* OBSHost: %s\n* Is recording: %t\n", r.obsHost, r.isRecording)
}

func (r *Recorder) storeRecording(path string, stopTime time.Time) error {
	_, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			msg := "recording doesn't exist yet, we should wait?"
			slog.Error(msg)
			return errors.New(msg)
		} else {
			slog.Error(err.Error())
			return err
		}
	}

	r.currRecording.End = stopTime

	if r.currRecording.End.Sub(r.currRecording.Start) < 3*time.Second {
		// Likely a reset, we should discard the recording
		err := os.Remove(path)
		if err != nil {
			slog.Error("log is < 3 seconds, but could not delete recording", "err", err.Error())
			return err
		}

		r.currRecording = nil
		return nil
	}

	filename := filepath.Base(path)
	newPath := filepath.Join(r.recordingPath, filename)
	err = os.Rename(path, newPath)
	if err != nil {
		slog.Error(err.Error())
		return err
	}
	slog.Debug("moved file to recording dir", "path", newPath)
	r.currRecording.Recording = newPath

	metaPath := filepath.Join(r.recordingPath, fmt.Sprintf(".meta_%s.json", r.currRecording.Start.Format("2006-01-02_15-04-05")))
	file, err := os.Create(metaPath)
	if err != nil {
		slog.Error(err.Error())
		return err
	}
	defer file.Close()
	enc := json.NewEncoder(file)
	if err := enc.Encode(r.currRecording); err != nil {
		slog.Error(err.Error())
		return err
	}
	slog.Debug("wrote metadata", "path", metaPath)

	r.currRecording = nil

	return nil
}

func (r *Recorder) startRecord(event RecordRequestEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.isRecording {
		slog.Debug("got request to start recording, already recording")
		return ErrAlreadyInDesiredRecordingState
	}

	if !r.isOBSRunning() {
		return ErrOBSNotRunning
	}

	_, err := r.obsClient.Record.StartRecord(&record.StartRecordParams{})
	if err != nil {
		return err
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for OBS to start recording")
		}
		resp, err := r.obsClient.Record.GetRecordStatus()
		if err != nil {
			return err
		}
		if resp.OutputActive {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.isRecording = true

	r.currRecording = &RecordingMetadata{
		Boss:       *event.boss,
		Start:      event.timestamp,
		Difficulty: *event.difficulty,
	}
	slog.Debug("started recording")
	return nil
}

func (r *Recorder) stopRecord(doWait bool) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.isRecording {
		slog.Debug("got request to stop recording, already not recording")
		return "", ErrAlreadyInDesiredRecordingState
	}

	if !r.isOBSRunning() {
		return "", ErrOBSNotRunning
	}

	if doWait {
		// Kinda gross but an extra three seconds on the recording feels nice
		time.Sleep(3 * time.Second)
	}

	stopResp, err := r.obsClient.Record.StopRecord()
	if err != nil {
		return "", err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(deadline) {
			return "", errors.New("timed out waiting for OBS to stop recording")
		}
		resp, err := r.obsClient.Record.GetRecordStatus()
		if err != nil {
			return "", err
		}
		if !resp.OutputActive {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	r.isRecording = false

	if stopResp != nil {
		r.currRecording.Recording = stopResp.OutputPath
		return stopResp.OutputPath, nil
	}

	return "", ErrNoOutputPathReturned
}

func (r *Recorder) Record() error {
	defer func() {
		if r.isOBSRunning() {
			r.obsClient.Disconnect()
		}
	}()

	for {
		select {
		case event := <-r.RecordRequestChan:
			switch event.eventType {
			case RecordRequestStart:
				err := r.startRecord(event)
				if err != nil && err != ErrAlreadyInDesiredRecordingState {
					slog.Error("error starting recording", "err", err.Error())
				}

			case RecordRequestSave:
				output, err := r.stopRecord(true)
				if err != nil {
					slog.Error(err.Error())
				} else if err := r.storeRecording(output, event.timestamp); err != nil {
					slog.Error("error storing recording", "err", err.Error())
				}
			case RecordRequestStop:
				output, err := r.stopRecord(false)
				if err != nil {
					if err != ErrAlreadyInDesiredRecordingState && err != ErrOBSNotRunning {
						slog.Error("error stopping recording", "err", err.Error())
					}
				} else if output != "" {
					if err := r.storeRecording(output, event.timestamp); err != nil {
						slog.Error("error storing recording", "err", err.Error())
					}
				}
			default:
				return fmt.Errorf("unknown event code received: %d", event.eventType)
			}
		case <-r.ctx.Done():
			output, err := r.stopRecord(false)
			if err != nil {
				if err != ErrAlreadyInDesiredRecordingState && err != ErrOBSNotRunning {
					slog.Error("error stopping recording", "err", err.Error())
				}
			} else if output != "" {
				if err := r.storeRecording(output, time.Now()); err != nil {
					slog.Error("error storing recording", "err", err.Error())
				}
			}
			return nil
		}
	}
}
