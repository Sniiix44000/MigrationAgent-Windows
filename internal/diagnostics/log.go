// Package diagnostics writes machine-readable and operator-readable records.
package diagnostics

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type Record struct {
	At        time.Time `json:"at"`
	Component string    `json:"component"`
	Step      string    `json:"step"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	ElapsedMS int64     `json:"elapsedMs,omitempty"`
}

// Write accepts only caller-defined steps and messages. Never pass an error,
// a command line, input data, or a response body to it.
func Write(directory, component, step, code, message string, elapsed time.Duration) error {
	if directory == "" {
		return nil
	}
	event := Record{time.Now().UTC(), component, step, code, message, elapsed.Milliseconds()}
	debug, err := json.Marshal(event)
	if err != nil {
		return err
	}
	human := fmt.Sprintf("%s [%s] %s — %s (%s)\n", event.At.Format(time.RFC3339), component, step, message, code)
	if err = appendRecord(filepath.Join(directory, "debug.jsonl"), append(debug, '\n')); err != nil {
		return err
	}
	return appendRecord(filepath.Join(directory, "operations.log"), []byte(human))
}

func appendRecord(path string, record []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	n, err := file.Write(record)
	if err == nil && n != len(record) {
		return io.ErrShortWrite
	}
	return err
}
