package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"migrationagent-windows/internal/transport"
)

func TestSendAndApplyRemoteDelta(t *testing.T) {
	rootDir, sourceDir := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const token = "fixture-transfer-token"
	t.Setenv("MIGRATION_AGENT_TRANSFER_TOKEN", token)
	receiver := httptest.NewTLSServer(transport.NewReceiver(root, token, 16<<20))
	defer receiver.Close()

	ca := filepath.Join(sourceDir, "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: receiver.Certificate().Raw})
	if err := os.WriteFile(ca, cert, 0600); err != nil {
		t.Fatal(err)
	}
	base, current, delta := filepath.Join(sourceDir, "base.raw"), filepath.Join(sourceDir, "current.raw"), filepath.Join(sourceDir, "update.delta")
	for name, data := range map[string]string{base: "test 1", current: "test 2"} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runOK := func(stdout io.Writer, args ...string) {
		t.Helper()
		var stderr bytes.Buffer
		if code := run(t.Context(), args, stdout, &stderr, nil); code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, &stderr)
		}
	}
	send := func(path string) string {
		t.Helper()
		var out bytes.Buffer
		runOK(&out, "send", "-endpoint", receiver.URL, "-ca", ca, "-file", path)
		var result transport.Result
		if err := json.NewDecoder(&out).Decode(&result); err != nil || len(result.SHA256) != 64 {
			t.Fatalf("invalid receipt: %+v, %v", result, err)
		}
		return filepath.Join(rootDir, result.SHA256+".blob")
	}
	runOK(io.Discard, "delta", "-base", base, "-current", current, "-output", delta)
	remoteBase, remoteDelta := send(base), send(delta)
	final := filepath.Join(rootDir, "final.raw")
	runOK(io.Discard, "apply", "-base", remoteBase, "-delta", remoteDelta, "-output", final)
	data, err := os.ReadFile(final)
	if err != nil || string(data) != "test 2" {
		t.Fatalf("reconstructed image = %q, %v", data, err)
	}
}
