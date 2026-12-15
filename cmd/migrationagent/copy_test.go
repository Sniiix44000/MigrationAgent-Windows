package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestDeltaCommands(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.raw")
	current := filepath.Join(dir, "current.raw")
	patch := filepath.Join(dir, "next.delta")
	output := filepath.Join(dir, "final.raw")
	for name, contents := range map[string]string{base: "before", current: "after!"} {
		if err := os.WriteFile(name, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var diagnostics bytes.Buffer
	if code := run(t.Context(), []string{"delta", "-base", base, "-current", current, "-output", patch}, io.Discard, &diagnostics, nil); code != 0 {
		t.Fatalf("delta exit %d: %s", code, &diagnostics)
	}
	if code := run(t.Context(), []string{"apply", "-base", base, "-delta", patch, "-output", output}, io.Discard, &diagnostics, nil); code != 0 {
		t.Fatalf("apply exit %d: %s", code, &diagnostics)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "after!" {
		t.Fatalf("output is %q: %v", data, err)
	}

	if err := os.WriteFile(base, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	badOutput := filepath.Join(dir, "unverified.raw")
	args := []string{"apply", "-base", base, "-delta", patch, "-output", badOutput}
	if code := run(t.Context(), args, io.Discard, &diagnostics, nil); code != 1 {
		t.Fatalf("apply wrong base exit %d: %s", code, &diagnostics)
	}
	if _, err := os.Stat(badOutput); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed output was published: %v", err)
	}

	if err := publishFile(output, func(*os.File) error {
		t.Fatal("write called for an existing output")
		return nil
	}); err == nil {
		t.Fatal("existing output was accepted")
	}
}

func TestPublishFileCleansUpAfterWriteFailureAndCompetingOutput(t *testing.T) {
	for _, competing := range []bool{false, true} {
		t.Run(map[bool]string{false: "write failure", true: "competing output"}[competing], func(t *testing.T) {
			dir := t.TempDir()
			output := filepath.Join(dir, "image.raw")
			writeFailure := errors.New("capture failed")
			err := publishFile(output, func(file *os.File) error {
				if _, err := file.WriteString("partial capture"); err != nil {
					return err
				}
				if competing {
					return os.WriteFile(output, []byte("other output"), 0600)
				}
				return writeFailure
			})
			if err == nil || (!competing && !errors.Is(err, writeFailure)) {
				t.Fatalf("expected failure, got %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !competing && len(entries) != 0 {
				t.Fatalf("failed capture left files: %v", entries)
			}
			if competing {
				data, err := os.ReadFile(output)
				if err != nil || string(data) != "other output" || len(entries) != 1 {
					t.Fatalf("competing output or cleanup incorrect: %q, %v, %v", data, entries, err)
				}
			}
		})
	}
}
