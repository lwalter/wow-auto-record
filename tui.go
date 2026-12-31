package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/table"
	tea "charm.land/bubbletea/v2"
)

type model struct {
	loading           bool
	loadRecordingsErr error
	openRecordingErr  error
	recordingPath     string
	recordings        []RecordingMetadata
	// todo do I need these?
	width  int
	height int
	table  table.Model
}

type recordingsLoadedMsg struct {
	recordings []RecordingMetadata
	err        error
}
type recordingOpenedMsg struct {
	err error
}

var ErrNoRecordings = errors.New("no records found")

func newModel(recordingPath string) model {
	return model{recordingPath: recordingPath, loading: true}
}

func (m *model) initTable() error {
	if len(m.recordings) == 0 {
		return ErrNoRecordings
	}

	columns := []table.Column{
		{Title: "Boss", Width: 15},
		{Title: "Difficulty", Width: 15},
		{Title: "Pull Time", Width: 15},
	}

	rows := []table.Row{}
	for _, r := range m.recordings {
		row := table.Row{
			r.Boss, r.Difficulty.String(), r.FormatStart(),
		}
		rows = append(rows, row)
	}
	m.table = table.New(
		table.WithColumns(columns),
		table.WithRows(rows),
		table.WithFocused(true),
	)

	return nil
}

func (m *model) resizeTable() {
	helpHeight := strings.Count(m.table.HelpView(), "\n") + 1
	m.table.SetWidth(m.width)
	m.table.SetHeight(max(m.height-helpHeight-4, 2))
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

	// Descending sort so more recent recordings are at the top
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

func playRecordingCmd(rec RecordingMetadata) tea.Cmd {
	return func() tea.Msg {
		return recordingOpenedMsg{err: rec.Open()}
	}
}

func (m model) Init() tea.Cmd {
	return loadRecordingsCmd(m.recordingPath)
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case recordingsLoadedMsg:
		m.loading = false
		m.loadRecordingsErr = msg.err
		if msg.err != nil {
			// todo handle add an error field to the model
			break
		}
		m.recordings = msg.recordings
		m.initTable()
		m.resizeTable()
	case recordingOpenedMsg:
		m.openRecordingErr = msg.err
		if msg.err != nil {
			// todo handle add an error field to the model
			break
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeTable()

	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "enter":
			slog.Debug("hit enter")
			i := m.table.Cursor()
			if i < 0 || i >= len(m.recordings) {
				return m, nil
			}
			rec := m.recordings[i]
			return m, playRecordingCmd(rec)
		case "h":
			slog.Debug("h")
		}
	}

	var cmd tea.Cmd
	m.table, cmd = m.table.Update(msg)
	return m, cmd
}

func (m model) View() tea.View {
	var builder strings.Builder
	switch {
	case m.loading:
		builder.WriteString("Loading...")
	case m.loadRecordingsErr != nil:
		fmt.Fprintf(&builder, "Error loading recordings: %s", m.loadRecordingsErr)
	case m.openRecordingErr != nil:
		fmt.Fprintf(&builder, "Error opening recordings: %s", m.openRecordingErr)
	case len(m.recordings) == 0:
		builder.WriteString("No recordings found")
	default:
		fmt.Fprintf(&builder, "%s\n\n%s", m.table.View(), m.table.HelpView())
	}
	v := tea.NewView("Recordings: " + m.recordingPath + "\n" + builder.String() + "\n\nq: quit")
	v.AltScreen = true
	return v
}

func runTUI(recordingPath string) error {
	_, err := tea.NewProgram(newModel(recordingPath)).Run()
	return err
}
