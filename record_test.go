package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

var errOBSDown = errors.New("obs is down")

// fakeOBS mocks the real OBS for testing.
type fakeOBS struct {
	mu        sync.Mutex
	dir       string
	down      bool
	neverRuns bool
	recording bool
	starts    int
	stops     int
}

func (f *fakeOBS) set(change func(*fakeOBS)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeOBS) connect() (obsClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errOBSDown
	}
	return f, nil
}

func (f *fakeOBS) StartRecording() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return errOBSDown
	}
	f.starts++
	f.recording = !f.neverRuns
	return nil
}

func (f *fakeOBS) StopRecording() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return "", errOBSDown
	}
	f.stops++
	if !f.recording {
		return "", errors.New("not recording")
	}
	f.recording = false
	path := filepath.Join(f.dir, fmt.Sprintf("%d.mkv", f.starts))
	return path, os.WriteFile(path, nil, 0o600)
}

func (f *fakeOBS) IsRecording() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return false, errOBSDown
	}
	return f.recording, nil
}

func (f *fakeOBS) Close() error { return nil }

type harness struct {
	t      *testing.T
	obs    *fakeOBS
	rec    *Recorder
	events chan RecordRequestEvent
	dir    string
	stop   func() // cancels Run and waits for it to return
}

// runRecorder runs test with a recorder on synctest's fake clock.
func runRecorder(t *testing.T, test func(h *harness)) {
	t.Helper()
	obsDir, recDir := t.TempDir(), t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		h := &harness{t: t, obs: &fakeOBS{dir: obsDir}, dir: recDir, events: make(chan RecordRequestEvent, 8)}
		h.rec = NewRecorder(h.events, "", "", recDir)
		h.rec.connect = h.obs.connect

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- h.rec.Run(ctx) }()
		h.stop = sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Run returned %v", err)
			}
		})
		defer h.stop()
		test(h)
	})
}

func (h *harness) send(kind RecordRequest, boss string) {
	difficulty := Difficulty(RetailHeroic)
	h.events <- RecordRequestEvent{eventType: kind, boss: &boss, difficulty: &difficulty, timestamp: time.Now()}
	synctest.Wait()
}

func (h *harness) wantStatus(want RecorderStatus) {
	h.t.Helper()
	synctest.Wait()
	if got := h.rec.Status(); got != want {
		h.t.Errorf("status = %+v, want %+v", got, want)
	}
}

func (h *harness) wantSaved(bosses ...string) []RecordingMetadata {
	h.t.Helper()
	paths, err := filepath.Glob(filepath.Join(h.dir, ".meta_*.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	if len(paths) != len(bosses) {
		h.t.Fatalf("saved %d recordings, want %d", len(paths), len(bosses))
	}
	recs := make([]RecordingMetadata, len(paths))
	for i, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			h.t.Fatal(err)
		}
		if err := json.Unmarshal(data, &recs[i]); err != nil {
			h.t.Fatal(err)
		}
		if recs[i].Boss != bosses[i] {
			h.t.Errorf("recording %d is %q, want %q", i, recs[i].Boss, bosses[i])
		}
		if _, err := os.Stat(recs[i].Recording); err != nil {
			h.t.Error(err)
		}
	}
	return recs
}

func TestRecorderSavesEncounter(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.send(RecordRequestStart, "A")
		h.wantStatus(RecorderStatus{Connected: true, Recording: true, Boss: "A"})
		time.Sleep(time.Minute)
		h.send(RecordRequestSave, "A")

		time.Sleep(recordingTail - time.Millisecond)
		h.wantStatus(RecorderStatus{Connected: true, Recording: true, Boss: "A"})
		time.Sleep(time.Second)
		h.wantStatus(RecorderStatus{Connected: true})

		recs := h.wantSaved("A")
		if got := recs[0].End.Sub(recs[0].Start); got != time.Minute {
			t.Errorf("duration = %s, want 1m without the tail", got)
		}
	})
}

func TestRecorderDiscardsShortEncounter(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.send(RecordRequestStart, "A")
		time.Sleep(time.Second)
		h.send(RecordRequestSave, "A")
		time.Sleep(5 * time.Second)
		h.wantStatus(RecorderStatus{Connected: true})
		h.wantSaved()
	})
}

func TestRecorderRecoversWhenOBSDies(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.send(RecordRequestStart, "A")
		time.Sleep(10 * time.Second)
		h.obs.set(func(f *fakeOBS) { f.down, f.recording = true, false })
		time.Sleep(2 * time.Second)
		h.send(RecordRequestSave, "A")
		time.Sleep(10 * time.Second)
		h.obs.set(func(f *fakeOBS) { f.down = false })
		time.Sleep(2 * time.Second)
		h.wantStatus(RecorderStatus{Connected: true})

		h.send(RecordRequestStart, "B")
		time.Sleep(time.Minute)
		h.send(RecordRequestSave, "B")
		time.Sleep(5 * time.Second)
		h.wantSaved("B")
	})
}

func TestRecorderSavesAfterReconnect(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.send(RecordRequestStart, "A")
		time.Sleep(10 * time.Second)
		h.obs.set(func(f *fakeOBS) { f.down = true })
		time.Sleep(2 * time.Second)
		h.send(RecordRequestSave, "A")
		time.Sleep(10 * time.Second)
		h.wantSaved()
		h.obs.set(func(f *fakeOBS) { f.down = false })
		time.Sleep(2 * time.Second)
		h.wantStatus(RecorderStatus{Connected: true})
		h.wantSaved("A")
	})
}

func TestRecorderStopsOBSWhenStartTimesOut(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.obs.set(func(f *fakeOBS) { f.neverRuns = true })
		h.send(RecordRequestStart, "A")
		time.Sleep(obsTimeout + time.Second)
		h.wantStatus(RecorderStatus{Connected: true})
		h.obs.set(func(f *fakeOBS) {
			if f.stops != 1 {
				t.Errorf("OBS was told to stop %d times, want 1", f.stops)
			}
		})
	})
}

func TestRecorderNewPullDuringTail(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.send(RecordRequestStart, "A")
		time.Sleep(time.Minute)
		h.send(RecordRequestSave, "A")
		time.Sleep(time.Second)
		h.send(RecordRequestStart, "B")
		h.wantSaved("A")
		time.Sleep(time.Minute)
		h.send(RecordRequestSave, "B")
		time.Sleep(5 * time.Second)
		h.wantSaved("A", "B")
	})
}

func TestRecorderSavesOnShutdown(t *testing.T) {
	runRecorder(t, func(h *harness) {
		h.send(RecordRequestStart, "A")
		time.Sleep(time.Minute)
		h.stop()
		h.wantSaved("A")
	})
}
