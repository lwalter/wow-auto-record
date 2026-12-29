package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

type model struct {
	loading       bool
	err           error
	recordingPath string
	recordings    []RecordingMetadata
	width         int
	height        int
}

type recordingsLoadedMsg struct {
	recordings []RecordingMetadata
	err        error
}

func newModel(recordingPath string) model {
	return model{recordingPath: recordingPath, loading: true}
}

func loadRecordings(dir string) ([]RecordingMetadata, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	metas := []RecordingMetadata{}
	for _, file := range files {
		if !strings.Contains(file.Name(), ".meta") || !strings.Contains(file.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return nil, err
		}
		var meta RecordingMetadata
		if err := json.Unmarshal(data, &meta); err != nil {
			// could not deserialize current file, skip it and keep the rest
			slog.Warn("skipping unreadable metadata", "file", file.Name(), "err", err)
			continue
		}

		_, err = os.Stat(meta.Recording)
		if err != nil {
			// File might not exist or invalid permissions, lets omit this from the TUI
			slog.Warn("skipping unavailable recording", "file", file.Name(), "err", err)
			continue
		}

		metas = append(metas, meta)
	}

	slices.SortFunc(metas, func(x, y RecordingMetadata) int {
		return y.Start.Compare(x.Start)
	})

	return metas, nil
}

func loadRecordingsCmd(dir string) tea.Cmd {
	return func() tea.Msg {
		recs, err := loadRecordings(dir)
		if err != nil {
			slog.Error("couldn't load recordings", "dir", dir, "err", err)
		} else {
			slog.Debug("loaded recordings", "count", len(recs))
		}
		return recordingsLoadedMsg{recordings: recs, err: err}
	}
}

func (m model) Init() tea.Cmd {
	return loadRecordingsCmd(m.recordingPath)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case recordingsLoadedMsg:
		m.loading = false
		m.recordings = msg.recordings
		m.err = msg.err
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		}
	}

	return m, nil
}

func (m model) View() tea.View {
	var builder strings.Builder
	switch {
	case m.loading:
		builder.WriteString("Loading...")
	case m.err != nil:
		fmt.Fprintf(&builder, "Error loading recordings: %s", m.err)
	case len(m.recordings) == 0:
		builder.WriteString("No recordings found")
	default:
		for _, r := range m.recordings {
			fmt.Fprintf(&builder, "%s\n", r.String())
		}
	}
	v := tea.NewView("Recordings: " + m.recordingPath + "\n" + builder.String() + "\n\nq: quit")
	v.AltScreen = true
	return v
}

func runTUI(recordingPath string) error {
	_, err := tea.NewProgram(newModel(recordingPath)).Run()
	return err
}
