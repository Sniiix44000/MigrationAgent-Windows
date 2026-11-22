package transport

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
)

func NewReceiver(root *os.Root, token string, maxBytes int64) http.Handler {
	handler := &receiver{root: root, token: sha256.Sum256([]byte(token)), enabled: token != "", maxBytes: maxBytes}
	mux := http.NewServeMux()
	mux.Handle(artifactPath+"{id}", handler)
	return mux
}

type receiver struct {
	root     *os.Root
	token    [sha256.Size]byte
	enabled  bool
	maxBytes int64
	mu       sync.Mutex
}

func (s *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	got := sha256.Sum256([]byte(token))
	if !s.enabled || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(got[:], s.token[:]) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	id := r.PathValue("id")
	if len(id) != 2*sha256.Size || id != strings.ToLower(id) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, err := hex.DecodeString(id); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	length, err := parseNumber(r.Header.Get(lengthHeader))
	if err != nil || length == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if length > s.maxBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if r.Method != http.MethodHead && r.Method != http.MethodPatch && r.Method != http.MethodPost {
		w.Header().Set("Allow", "HEAD, PATCH, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.mu.TryLock() {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer s.mu.Unlock()

	if r.Method == http.MethodHead {
		w.Header().Set("Accept-Encoding", "gzip")
	}
	final, part := id+".blob", "."+id+".part"
	if info, err := s.root.Lstat(final); err == nil {
		if !info.Mode().IsRegular() || info.Size() != length || r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusConflict)
			return
		}
		respondOffset(w, r.Method, length)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var offset int64
	if info, err := s.root.Lstat(part); err == nil {
		if !info.Mode().IsRegular() || info.Size() > length {
			w.WriteHeader(http.StatusConflict)
			return
		}
		offset = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	switch r.Method {
	case http.MethodHead:
		respondOffset(w, r.Method, offset)
	case http.MethodPatch:
		requested, err := parseNumber(r.Header.Get(offsetHeader))
		if err != nil || r.ContentLength <= 0 || r.ContentLength > chunkSize {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body io.Reader = r.Body
		decodedLength := r.ContentLength
		encoding := r.Header.Get("Content-Encoding")
		switch encoding {
		case "", "identity":
		case "gzip":
			decodedLength, err = parseNumber(r.Header.Get(chunkLengthHeader))
			if err != nil || decodedLength == 0 || decodedLength > chunkSize {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		default:
			w.Header().Set("Accept-Encoding", "gzip")
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		if requested != offset || decodedLength > length-offset {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if encoding == "gzip" {
			data, err := decodeChunk(r.Body, decodedLength, r.Header.Get(chunkDigestHeader))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			body = bytes.NewReader(data)
		}
		s.appendChunk(w, part, offset, decodedLength, body)
	case http.MethodPost:
		if offset != length {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.publish(w, r, part, final, id, length)
	}
}

func decodeChunk(body io.Reader, length int64, checksum string) ([]byte, error) {
	compressed := bufio.NewReader(body)
	decoder, err := gzip.NewReader(compressed)
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	decoder.Multistream(false)
	data, err := io.ReadAll(io.LimitReader(decoder, length+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != length {
		return nil, errors.New("invalid decompressed chunk length")
	}
	if _, err := compressed.ReadByte(); err != io.EOF {
		return nil, errors.New("invalid end of compressed chunk")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != checksum {
		return nil, errors.New("invalid decompressed chunk checksum")
	}
	return data, nil
}

func (s *receiver) appendChunk(w http.ResponseWriter, part string, offset, length int64, body io.Reader) {
	file, err := s.root.OpenFile(part, os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, err = io.CopyN(file, body, length)
	if err == nil {
		err = file.Sync()
	}
	if err != nil {
		rollbackErr := errors.Join(file.Truncate(offset), file.Sync())
		status := http.StatusInternalServerError
		if rollbackErr == nil && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
			status = http.StatusBadRequest
		}
		w.WriteHeader(status)
		return
	}
	respondOffset(w, http.MethodPatch, offset+length)
}

func (s *receiver) publish(w http.ResponseWriter, r *http.Request, part, final, id string, length int64) {
	file, err := s.root.Open(part)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	actual, err := digest(r.Context(), file, length)
	if err := errors.Join(err, file.Close()); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if actual != id {
		if err := s.root.Remove(part); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	if err := s.root.Link(part, final); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	// Publication succeeded. A cleanup failure can only leave an extra link.
	_ = s.root.Remove(part)
	respondOffset(w, r.Method, length)
}

func respondOffset(w http.ResponseWriter, method string, offset int64) {
	w.Header().Set(offsetHeader, strconv.FormatInt(offset, 10))
	if method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
}
