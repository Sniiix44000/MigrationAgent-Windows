// Package transport exchanges migration artifacts over authenticated HTTPS.
package transport

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

const (
	chunkSize         = 8 << 20
	artifactPath      = "/v1/artifacts/"
	offsetHeader      = "Upload-Offset"
	lengthHeader      = "Upload-Length"
	chunkLengthHeader = "Upload-Chunk-Length"
	chunkDigestHeader = "Upload-Chunk-SHA256"
)

type Result struct {
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	ResumedFrom int64  `json:"resumedFrom"`
	WireBytes   int64  `json:"wireBytes"`
	SentBytes   int64  `json:"sentBytes"`
}

func Send(ctx context.Context, client *http.Client, endpoint, token string, source io.ReaderAt, size int64) (Result, error) {
	target, err := url.Parse(endpoint)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil ||
		(target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.ForceQuery || target.Fragment != "" {
		return Result{}, errors.New("endpoint must be an HTTPS origin")
	}
	if token == "" || size <= 0 {
		return Result{}, errors.New("an access token and a nonempty artifact are required")
	}
	id, err := digest(ctx, io.NewSectionReader(source, 0, size), size)
	if err != nil {
		return Result{}, fmt.Errorf("hash artifact: %w", err)
	}
	target.Path, target.RawPath = artifactPath+id, ""
	result := Result{SHA256: id, Size: size}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var supportsGzip bool
	request := func(method string, offset, length int64, body io.Reader, checksum string, expected int) (int64, error) {
		req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(lengthHeader, strconv.FormatInt(size, 10))
		if method == http.MethodPatch {
			req.Header.Set(offsetHeader, strconv.FormatInt(offset, 10))
			if checksum == "" {
				req.ContentLength = length
			} else {
				req.Header.Set("Content-Encoding", "gzip")
				req.Header.Set(chunkLengthHeader, strconv.FormatInt(length, 10))
				req.Header.Set(chunkDigestHeader, checksum)
			}
		}
		response, err := noRedirect.Do(req)
		if err != nil {
			return 0, err
		}
		defer response.Body.Close()
		if response.StatusCode != expected {
			return 0, fmt.Errorf("receiver rejected %s: HTTP %d", method, response.StatusCode)
		}
		if method == http.MethodHead {
			supportsGzip = response.Header.Get("Accept-Encoding") == "gzip"
		}
		return parseNumber(response.Header.Get(offsetHeader))
	}

	offset, err := request(http.MethodHead, 0, 0, nil, "", http.StatusOK)
	if err != nil {
		return result, err
	}
	if offset > size {
		return result, errors.New("receiver offset exceeds artifact size")
	}
	result.ResumedFrom = offset
	for offset < size {
		length := min(int64(chunkSize), size-offset)
		var body io.Reader = io.NewSectionReader(source, offset, length)
		wireLength := length
		var checksum string
		if supportsGzip {
			raw, err := io.ReadAll(contextReader{ctx, body})
			if err != nil {
				return result, err
			}
			if int64(len(raw)) != length {
				return result, io.ErrUnexpectedEOF
			}
			body = bytes.NewReader(raw)
			var compressed bytes.Buffer
			encoder, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
			if err != nil {
				return result, err
			}
			_, writeErr := encoder.Write(raw)
			if err := errors.Join(writeErr, encoder.Close()); err != nil {
				return result, err
			}
			if int64(compressed.Len()) < length {
				sum := sha256.Sum256(raw)
				checksum = hex.EncodeToString(sum[:])
				wireLength = int64(compressed.Len())
				body = &compressed
			}
		}
		acknowledged, err := request(http.MethodPatch, offset, length, body, checksum, http.StatusNoContent)
		if err != nil {
			return result, err
		}
		if acknowledged != offset+length {
			return result, errors.New("incorrect receiver offset after chunk")
		}
		offset = acknowledged
		result.SentBytes += length
		result.WireBytes += wireLength
	}
	acknowledged, err := request(http.MethodPost, size, 0, nil, "", http.StatusNoContent)
	if err == nil && acknowledged != size {
		err = errors.New("receiver did not confirm the completed artifact")
	}
	return result, err
}

func digest(ctx context.Context, src io.Reader, size int64) (string, error) {
	hash := sha256.New()
	n, err := io.Copy(hash, contextReader{ctx, src})
	if err != nil {
		return "", err
	}
	if n != size {
		return "", io.ErrUnexpectedEOF
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type contextReader struct {
	context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func parseNumber(value string) (int64, error) {
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < 0 {
		return 0, errors.New("invalid transfer length or offset")
	}
	return number, nil
}
