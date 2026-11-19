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
