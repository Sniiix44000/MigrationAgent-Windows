package replication

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestCandidateBlocksForExtents(t *testing.T) {
	reports := []FileExtentReport{{Complete: true, Extents: []VolumeExtent{
		{Offset: blockSize - 2, Length: 4},
		{Offset: 0, Length: 1},
		{Offset: blockSize * 3, Length: 1},
	}}}
	got, err := CandidateBlocksForExtents(blockSize*4, reports)
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{0, blockSize, blockSize * 3}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CandidateBlocksForExtents() = %v, want %v", got, want)
	}
	if _, err := CandidateBlocksForExtents(blockSize, []FileExtentReport{{Complete: false}}); err == nil {
		t.Fatal("incomplete extent report was accepted")
	}
	if _, err := CandidateBlocksForExtents(blockSize, []FileExtentReport{{Complete: true, Extents: []VolumeExtent{{Offset: blockSize, Length: 1}}}}); err == nil {
		t.Fatal("out-of-range extent was accepted")
	}
}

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
	if stats.BaseBytesRead != int64(len(base)) || stats.CurrentBytesRead != int64(len(current)) {
		t.Fatalf("unexpected scan byte counts: %+v", stats)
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

	if stats.StoredBytes != int64(len(patch)) || stats.StoredBytes >= stats.ChangedBytes {
		t.Fatalf("expected compressed delta, got %+v, file size %d", stats, len(patch))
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

func TestCompareChangedBlocks(t *testing.T) {
	base := bytes.Repeat([]byte{0x55}, 2*blockSize+7)
	current := bytes.Clone(base)
	clear(current[blockSize : 2*blockSize])
	current[len(current)-1] = 1

	stats, err := CompareChangedBlocks(t.Context(), bytes.NewReader(base), bytes.NewReader(current), []int64{blockSize})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Matched || stats.CandidateBlocks != 1 || stats.ActualBlocks != 2 ||
		stats.MatchedBlocks != 1 || stats.MissedBlocks != 1 || stats.FalsePositive != 0 {
		t.Fatalf("unexpected incomplete CBT comparison: %+v", stats)
	}
	if len(stats.MissedBlockOffsets) != 1 || stats.MissedBlockOffsets[0] != 2*blockSize || stats.MissedOffsetsTruncated {
		t.Fatalf("incorrect missed block coordinates: %+v", stats)
	}
	if stats.BaseBytesRead != int64(len(base)) || stats.CurrentBytesRead != int64(len(current)) {
		t.Fatalf("unexpected comparison read counts: %+v", stats)
	}

	stats, err = CompareChangedBlocks(t.Context(), bytes.NewReader(base), bytes.NewReader(current), []int64{blockSize, 2 * blockSize})
	if err != nil || !stats.Matched || stats.MissedBlocks != 0 {
		t.Fatalf("complete CBT comparison: %+v, %v", stats, err)
	}

	stats, err = CompareChangedBlocks(t.Context(), bytes.NewReader(base), bytes.NewReader(current), []int64{0, blockSize, 2 * blockSize})
	if err != nil || stats.FalsePositive != 1 {
		t.Fatalf("false-positive CBT comparison: %+v, %v", stats, err)
	}
}

func TestCompareChangedBlocksRejectsInvalidCandidates(t *testing.T) {
	image := bytes.NewReader(make([]byte, 2*blockSize))
	for _, candidates := range [][]int64{{1}, {blockSize, 0}, {0, 0}, {2 * blockSize}} {
		if _, err := CompareChangedBlocks(t.Context(), image, image, candidates); err == nil {
			t.Fatalf("accepted invalid candidates %v", candidates)
		}
	}
}

func TestFilterChangedCandidates(t *testing.T) {
	base := make([]byte, 3*blockSize+7)
	current := bytes.Clone(base)
	current[blockSize] = 1
	current[2*blockSize] = 2 // Outside the candidate list.
	current[len(current)-1] = 3

	baseImage, currentImage := bytes.NewReader(base), bytes.NewReader(current)
	candidates := []int64{0, blockSize, 3 * blockSize}
	filtered, bytesRead, err := FilterChangedCandidates(t.Context(), baseImage, currentImage, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(filtered, []int64{blockSize, 3 * blockSize}) || bytesRead != 2*blockSize+7 {
		t.Fatalf("unexpected filter output: %v, %d bytes", filtered, bytesRead)
	}
	stats, err := CompareChangedBlocks(t.Context(), baseImage, currentImage, filtered)
	if err != nil || stats.MissedBlocks != 1 || stats.FalsePositive != 0 ||
		!reflect.DeepEqual(stats.MissedBlockOffsets, []int64{2 * blockSize}) {
		t.Fatalf("unexpected coverage audit: %+v, %v", stats, err)
	}

	if _, _, err := FilterChangedCandidates(t.Context(), baseImage, currentImage, []int64{1}); err == nil {
		t.Fatal("accepted an unaligned candidate")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := FilterChangedCandidates(ctx, baseImage, currentImage, candidates); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestApplyLegacyDelta(t *testing.T) {
	base, current := []byte("old"), []byte("new")
	var patch, result bytes.Buffer
	header := deltaHeader{Magic: deltaMagicV1, Size: int64(len(base)), Base: sha256.Sum256(base), Final: sha256.Sum256(current)}
	for _, value := range []any{header, int64(0), current} {
		if err := binary.Write(&patch, binary.LittleEndian, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := Apply(t.Context(), &result, bytes.NewReader(base), &patch); err != nil || !bytes.Equal(result.Bytes(), current) {
		t.Fatalf("legacy delta result: %q, %v", result.Bytes(), err)
	}
}

func TestDeltaStoresTinyBlockUncompressed(t *testing.T) {
	base, current := bytes.NewReader([]byte{0}), bytes.NewReader([]byte{1})
	delta, err := os.CreateTemp(t.TempDir(), "delta")
	if err != nil {
		t.Fatal(err)
	}
	defer delta.Close()
	if _, err := Delta(t.Context(), delta, base, current); err != nil {
		t.Fatal(err)
	}
	patch, err := os.ReadFile(delta.Name())
	if err != nil {
		t.Fatal(err)
	}
	pos := binary.Size(deltaHeader{}) + 8
	if len(patch) != pos+5 || binary.LittleEndian.Uint32(patch[pos:]) != 0 {
		t.Fatalf("expected a single raw block")
	}
	var output bytes.Buffer
	if err := Apply(t.Context(), &output, base, bytes.NewReader(patch)); err != nil || !bytes.Equal(output.Bytes(), []byte{1}) {
		t.Fatalf("raw block result: %x, %v", output.Bytes(), err)
	}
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
