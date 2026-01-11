package main

import (
	"context"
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
)

type RecordRequest int

const (
	RecordRequestStart RecordRequest = iota
	RecordRequestSave
	RecordRequestStop
)

type RecordRequestEvent struct {
	eventType RecordRequest
	boss      *string
}

type Recorder struct {
	RecordRequestChan chan RecordRequestEvent
	ctx               context.Context
	obsClient         *goobs.Client
	isRecording       bool
	recordingPath     string
	recordStart       *time.Time
	mu                sync.Mutex
}

func NewRecorder(ctx context.Context, recordRequestChan chan RecordRequestEvent, host, pass, recordingPath string) (*Recorder, error) {
	// TODO: make this resilient to OBS not being started yet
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
		obsClient:         client,
		RecordRequestChan: recordRequestChan,
		recordingPath:     recordingPath,
		ctx:               ctx,
	}, nil
}

func (r *Recorder) DumpState() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("Recorder\n* Is recording: %t\n* Start time: %s\n", r.isRecording, r.recordStart)
}

func (r *Recorder) storeRecording(path string) error {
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
	filename := filepath.Base(path)
	newPath := filepath.Join(r.recordingPath, filename)
	err = os.Rename(path, newPath)
	if err != nil {
		slog.Error(err.Error())
		return err
	}

	slog.Debug("moved file to recording dir", "path", newPath)
	return nil
}

func (r *Recorder) startRecord() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.isRecording {
		slog.Debug("got request to start recording, already recording")
		return ErrAlreadyInDesiredRecordingState
	}

	_, err := r.obsClient.Record.StartRecord(&record.StartRecordParams{})
	if err != nil {
		return err
	}

	for {
		resp, err := r.obsClient.Record.GetRecordStatus()
		if err != nil {
			return err
		}

		if resp.OutputActive {
			break
		}
	}
	r.isRecording = true
	now := time.Now()
	r.recordStart = &now
	slog.Debug("started recording")
	return nil
}

func (r *Recorder) stopRecord() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.isRecording {
		slog.Debug("got request to stop recording, already not recording")
		return "", ErrAlreadyInDesiredRecordingState
	}

	stopResp, err := r.obsClient.Record.StopRecord()
	if err != nil {
		return "", err
	}
	for {
		resp, err := r.obsClient.Record.GetRecordStatus()
		if err != nil {
			return "", err
		}

		if !resp.OutputActive {
			break
		}
	}

	r.isRecording = false
	r.recordStart = nil

	if stopResp != nil {
		return stopResp.OutputPath, nil
	}

	return "", ErrNoOutputPathReturned
}

func (r *Recorder) Record() error {
	defer r.obsClient.Disconnect()

	for {
		select {
		case event := <-r.RecordRequestChan:
			switch event.eventType {
			case RecordRequestStart:
				err := r.startRecord()
				if err != nil && err != ErrAlreadyInDesiredRecordingState {
					slog.Error("error starting recording", "err", err.Error())
				}

			case RecordRequestSave:
				output, err := r.stopRecord()
				if err != nil {
					slog.Error(err.Error())
				} else {
					r.storeRecording(output)
				}
			case RecordRequestStop:
				output, err := r.stopRecord()
				if err != nil && err != ErrAlreadyInDesiredRecordingState {
					slog.Error("error stopping recording", "err", err.Error())
				} else if output != "" {
					r.storeRecording(output)
				}
			default:
				return fmt.Errorf("unknown event code received: %d", event)
			}
		case <-r.ctx.Done():
			output, err := r.stopRecord()
			if err != nil && err != ErrAlreadyInDesiredRecordingState {
				slog.Error("error stopping recording", "err", err.Error())
			} else if output != "" {
				r.storeRecording(output)
			}
			return nil
		}
	}
}
