//go:build !windows

package replication

import (
	"context"
	"errors"
	"encoding/json"
	"os"
)

type USNCheckpoint struct {
	VolumeID string `json:"volumeId"`
	JournalID uint64 `json:"journalId"`
	NextUSN int64 `json:"nextUsn"`
}

type USNReport struct {
	Checkpoint USNCheckpoint `json:"checkpoint"`
	Records int64 `json:"records"`
	Files int64 `json:"files"`
	FileReferences []uint64 `json:"fileReferences"`
	Reasons map[string]int64 `json:"reasons"`
}

func ReadNTFSJournal(context.Context, string, *USNCheckpoint, int64) (USNReport, error) {
	return USNReport{}, errors.New("NTFS USN journal tracking is supported only on Windows")
}

func LoadUSNCheckpoint(path string) (USNCheckpoint, error) {
	data, err := os.ReadFile(path); if err != nil { return USNCheckpoint{}, err }
	var checkpoint USNCheckpoint
	if err := json.Unmarshal(data, &checkpoint); err != nil { return USNCheckpoint{}, err }
	if checkpoint.VolumeID == "" || checkpoint.JournalID == 0 || checkpoint.NextUSN < 0 { return USNCheckpoint{}, errors.New("invalid USN checkpoint") }
	return checkpoint, nil
}

func SaveUSNCheckpoint(path string, checkpoint USNCheckpoint) error {
	data, err := json.MarshalIndent(checkpoint, "", "  "); if err != nil { return err }
	return os.WriteFile(path, append(data, '\n'), 0600)
}
