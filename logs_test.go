package main

import (
	"errors"
	"testing"
	"time"
)

func TestNewLogline(t *testing.T) {
	tests := []struct {
		name       string
		line       string
		wantErr    error
		wantAction string
		wantBoss   string
		wantDiff   Difficulty
		wantUTC    time.Time
	}{
		{
			name:       "encounter start with tz offset",
			line:       `3/17/2026 18:42:48.985-7  ENCOUNTER_START,3177,"Vorasius",14,30,2912`,
			wantAction: EncounterStart,
			wantBoss:   "Vorasius",
			wantDiff:   RetailNormal,
			wantUTC:    time.Date(2026, 3, 18, 1, 42, 48, 985_000_000, time.UTC),
		},
		{
			name:       "encounter end with tz offset",
			line:       `3/17/2026 18:43:29.987-7  ENCOUNTER_END,3177,"Vorasius",14,30,0,41024`,
			wantAction: EncounterEnd,
			wantBoss:   "Vorasius",
			wantDiff:   RetailNormal,
			wantUTC:    time.Date(2026, 3, 18, 1, 43, 29, 987_000_000, time.UTC),
		},
		{
			name:       "double-digit month",
			line:       `11/21/2026 20:00:00.000-7  ENCOUNTER_START,1234,"Test Boss",15,20,9999`,
			wantAction: EncounterStart,
			wantBoss:   "Test Boss",
			wantDiff:   RetailHeroic,
			wantUTC:    time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC),
		},
		{
			name:       "boss name with apostrophe",
			line:       `6/21/2026 18:35:36.128-7  ENCOUNTER_START,2068,"L'ura",8,5,1753`,
			wantAction: EncounterStart,
			wantBoss:   "L'ura",
			wantDiff:   8,
			wantUTC:    time.Date(2026, 6, 22, 1, 35, 36, 128_000_000, time.UTC),
		},
		{
			name:       "no timezone offset",
			line:       `3/17/2026 18:42:48.985  ENCOUNTER_START,3177,"Vorasius",16,20,2912`,
			wantAction: EncounterStart,
			wantBoss:   "Vorasius",
			wantDiff:   RetailMythic,
			wantUTC:    time.Date(2026, 3, 17, 18, 42, 48, 985_000_000, time.UTC),
		},
		{
			name:    "non-encounter line",
			line:    `3/17/2026 18:42:48.939-7  SPELL_AURA_REMOVED,Player-57-0DA5BC82,"Gabek",0x514`,
			wantErr: ErrIncompatibleLogLine,
		},
		{
			name:    "empty line",
			line:    "",
			wantErr: ErrIncompatibleLogLine,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ll, err := NewLogline(tt.line)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if ll.action != tt.wantAction {
				t.Errorf("action = %q, want %q", ll.action, tt.wantAction)
			}
			if ll.boss != tt.wantBoss {
				t.Errorf("boss = %q, want %q", ll.boss, tt.wantBoss)
			}
			if ll.difficulty != tt.wantDiff {
				t.Errorf("difficulty = %d, want %d", ll.difficulty, tt.wantDiff)
			}
			if !ll.timestamp.UTC().Equal(tt.wantUTC) {
				t.Errorf("timestamp = %v, want %v", ll.timestamp.UTC(), tt.wantUTC)
			}
		})
	}
}
