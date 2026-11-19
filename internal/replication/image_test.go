package replication

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

func TestDeltaReconstructsImage(t *testing.T) {
	base := bytes.Repeat([]byte{0x55}, 2*blockSize+4096)
	current := bytes.Clone(base)
	clear(current[blockSize : 2*blockSize])
	current[len(current)-1] = 1

	delta, err := os.CreateTemp(t.TempDir(), "delta")
	if err != nil {
		t.Fatal(err)
	}
	defer delta.Close()
	stats, err := Delta(t.Context(), delta, bytes.NewReader(base), bytes.NewReader(current))
	if err != nil {
		t.Fatal(err)
	}
	if stats.ChangedBlocks != 2 || stats.ChangedBytes != blockSize+4096 || stats.Size != int64(len(base)) {
		t.Fatalf("unexpected delta stats: %+v", stats)
	}
	patch, err := os.ReadFile(delta.Name())
	if err != nil {
		t.Fatal(err)
	}
	var result bytes.Buffer
	if err := Apply(t.Context(), &result, bytes.NewReader(base), bytes.NewReader(patch)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.Bytes(), current) {
		t.Fatal("reconstructed image differs from current")
	}

	t.Run("wrong base", func(t *testing.T) {
		wrong := bytes.Clone(base)
		wrong[0]++
		if err := Apply(t.Context(), &bytes.Buffer{}, bytes.NewReader(wrong), bytes.NewReader(patch)); err == nil {
			t.Fatal("wrong base accepted")
		}
	})
	t.Run("truncated delta", func(t *testing.T) {
		if err := Apply(t.Context(), &bytes.Buffer{}, bytes.NewReader(base), bytes.NewReader(patch[:len(patch)-1])); err == nil {
			t.Fatal("truncated delta accepted")
		}
	})
	t.Run("invalid offset", func(t *testing.T) {
		malformed := bytes.Clone(patch)
		pos := binary.Size(deltaHeader{})
		binary.LittleEndian.PutUint64(malformed[pos:], 1)
		if err := Apply(t.Context(), &bytes.Buffer{}, bytes.NewReader(base), bytes.NewReader(malformed)); err == nil {
			t.Fatal("misaligned offset accepted")
		}
	})
	t.Run("corrupted data", func(t *testing.T) {
		corrupted := bytes.Clone(patch)
		corrupted[len(corrupted)-1]++
		if err := Apply(t.Context(), &bytes.Buffer{}, bytes.NewReader(base), bytes.NewReader(corrupted)); err == nil {
			t.Fatal("corrupted delta accepted")
		}
	})
}

func TestCopyCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	source := bytes.NewReader([]byte("base"))
	var result bytes.Buffer
	if err := Copy(ctx, &result, source); !errors.Is(err, context.Canceled) || result.Len() != 0 {
		t.Fatalf("unexpected copy result: %d bytes, %v", result.Len(), err)
	}
}
