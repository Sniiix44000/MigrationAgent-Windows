package transport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const testToken = "transport-test-token"

func TestNetworkResumeAfterDisconnect(t *testing.T) {
	data := bytes.Repeat([]byte{1, 2, 3, 4, 5}, (2*chunkSize)/5)
	sum := sha256.Sum256(data)
	id := hex.EncodeToString(sum[:])
	root := testRoot(t)
	handler := NewReceiver(root, testToken, 3*chunkSize)
	var interrupted atomic.Bool
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && r.Header.Get(offsetHeader) == strconv.Itoa(chunkSize) &&
			interrupted.CompareAndSwap(false, true) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(first.Close)

	result, err := Send(t.Context(), first.Client(), first.URL, testToken, bytes.NewReader(data), int64(len(data)))
	if err == nil || !interrupted.Load() || result.SentBytes != chunkSize {
		t.Fatalf("interrupted transfer: %+v, %v", result, err)
	}
	first.Close()
	if _, err := root.Stat(id + ".blob"); !os.IsNotExist(err) {
		t.Fatalf("incomplete artifact published: %v", err)
	}

	next := httptest.NewTLSServer(NewReceiver(root, testToken, 3*chunkSize))
	t.Cleanup(next.Close)
	result, err = Send(t.Context(), next.Client(), next.URL, testToken, bytes.NewReader(data), int64(len(data)))
	if err != nil || result.ResumedFrom != chunkSize || result.SentBytes != int64(len(data)-chunkSize) || result.SHA256 != id {
		t.Fatalf("resumed transfer: %+v, %v", result, err)
	}
	file, err := root.ReadFile(id + ".blob")
	if err != nil || !bytes.Equal(file, data) {
		t.Fatalf("completed artifact mismatch: %d bytes, %v", len(file), err)
	}
	result, err = Send(t.Context(), next.Client(), next.URL, testToken, bytes.NewReader(data), int64(len(data)))
	if err != nil || result.SentBytes != 0 {
		t.Fatalf("idempotent transfer: %+v, %v", result, err)
	}
}

func TestReceiverRejectsInvalidChunksAndDigest(t *testing.T) {
	root := testRoot(t)
	handler := NewReceiver(root, testToken, chunkSize)
	id := strings.Repeat("a", 64)
	request := func(method, auth, offset, size, body string, contentLength int64, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, artifactPath+id, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		r.Header.Set(lengthHeader, size)
		r.Header.Set(offsetHeader, offset)
		r.ContentLength = contentLength
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s at %q returned %d, want %d", method, offset, w.Code, status)
		}
		return w
	}

	request(http.MethodHead, "", "", "4", "", 0, http.StatusUnauthorized)
	request(http.MethodHead, testToken, "", strconv.Itoa(chunkSize+1), "", 0, http.StatusRequestEntityTooLarge)
	request(http.MethodPatch, testToken, "1", "4", "test", 4, http.StatusConflict)
	request(http.MethodPatch, testToken, "0", "4", "te", 4, http.StatusBadRequest)
	w := request(http.MethodHead, testToken, "", "4", "", 0, http.StatusOK)
	if w.Header().Get(offsetHeader) != "0" {
		t.Fatalf("partial chunk was retained: %q", w.Header().Get(offsetHeader))
	}
	request(http.MethodPatch, testToken, "0", "4", "test", 4, http.StatusNoContent)
	request(http.MethodPost, testToken, "", "4", "", 0, http.StatusUnprocessableEntity)
	if _, err := root.Stat(id + ".blob"); !os.IsNotExist(err) {
		t.Fatalf("corrupted artifact published: %v", err)
	}
}

func testRoot(t *testing.T) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}
