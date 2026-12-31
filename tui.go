package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/table"
	tea "charm.land/bubbletea/v2"
)

type model struct {
	loading           bool
	loadRecordingsErr error
	openRecordingErr  error
	recordingPath     string
	recordings        []RecordingMetadata

	recorder  *Recorder
	obsStatus RecorderStatus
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

type tickMsg time.Time

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func newModel(recordingPath string, recorder *Recorder) model {
	m := model{
		recordingPath: recordingPath,
		loading:       true,
		recorder:      recorder,
	}
	columns := []table.Column{
		{Title: "Boss", Width: 25},
		{Title: "Difficulty", Width: 15},
		{Title: "Pull Time", Width: 25},
	}

	m.table = table.New(
		table.WithColumns(columns),
		table.WithFocused(true),
	)

	return m
}

func (m *model) rows() []table.Row {
	rows := make([]table.Row, len(m.recordings))
	for i, r := range m.recordings {
		row := table.Row{
			r.Boss, r.Difficulty.String(), r.FormatStart(),
		}
		rows[i] = row
	}
	return rows
}

func (m *model) calculateCursorPosition(recs []RecordingMetadata) int {
	cursor := m.table.Cursor()
	if len(m.recordings) == 0 {
		return 0
	}

	selected := m.recordings[cursor]
	cursor = slices.IndexFunc(recs, func(r RecordingMetadata) bool {
		return r.Recording == selected.Recording
	})

	if cursor == -1 {
		return 0
	}
	return cursor
}

func (m *model) setRecordings(recordings []RecordingMetadata) {
	cursor := m.calculateCursorPosition(recordings)
	m.recordings = recordings
	m.table.SetRows(m.rows())
	m.table.SetCursor(cursor)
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
			continue
		}

		if _, err := os.Stat(meta.Recording); err != nil {
			// File might not exist or invalid permissions, lets omit this from the TUI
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
		if m.loadRecordingsErr == nil {
			m.setRecordings(msg.recordings)
		}
		m.obsStatus = m.recorder.Status()
		m.resizeTable()
		return m, tick()
	case recordingOpenedMsg:
		m.openRecordingErr = msg.err
		return m, nil

	case tickMsg:
		return m, loadRecordingsCmd(m.recordingPath)

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeTable()

	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "enter":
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

	// Ensures key presses are passed to the table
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

	v := tea.NewView("Recordings: " + m.recordingPath + "\n" + "OBS Status: " + m.obsStatus.String() + "\n" + builder.String() + "\n\nq: quit")
	v.AltScreen = true
	return v
}

func runTUI(ctx context.Context, recorder *Recorder) error {
	_, err := tea.NewProgram(
		newModel(recorder.recordingPath, recorder),
		tea.WithContext(ctx),
		tea.WithoutSignalHandler(),
	).Run()
	return err
}
