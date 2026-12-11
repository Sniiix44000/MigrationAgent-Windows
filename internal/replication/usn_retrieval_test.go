package replication

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"testing"
)

func retrievalPage(start int64, runs ...[2]int64) []byte {
	b := make([]byte, 16+16*len(runs))
	binary.LittleEndian.PutUint32(b, uint32(len(runs)))
	binary.LittleEndian.PutUint64(b[8:], uint64(start))
	for i, run := range runs {
		binary.LittleEndian.PutUint64(b[16+i*16:], uint64(run[0]))
		binary.LittleEndian.PutUint64(b[24+i*16:], uint64(run[1]))
	}
	return b
}

func TestReadRetrievalExtentsContinuesShortPartialPage(t *testing.T) {
	var starts []int64
	got, err := readRetrievalExtents(context.Background(), 4096, func(start int64) ([]byte, bool, error) {
		starts = append(starts, start)
		switch start {
		case 0:
			// A small partial page must not be mistaken for a complete one.
			return retrievalPage(0, [2]int64{2, 10}), true, nil
		case 2:
			return retrievalPage(2, [2]int64{4, -1}, [2]int64{5, 20}), false, nil
		default:
			return nil, false, errors.New("unexpected VCN")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(starts, []int64{0, 2}) || !reflect.DeepEqual(got, []VolumeExtent{{40960, 8192}, {81920, 4096}}) {
		t.Fatalf("starts=%v extents=%v", starts, got)
	}
}

func TestReadRetrievalExtentsRejectsIncompleteResponses(t *testing.T) {
	tests := []struct {
		name string
		page []byte
		more bool
	}{
		{"short header", []byte{1, 2}, false},
		{"partial without progress", retrievalPage(0), true},
		{"starting VCN beyond request", retrievalPage(1, [2]int64{2, 1}), false},
		{"non-increasing VCN", retrievalPage(0, [2]int64{0, 1}), false},
		{"invalid LCN", retrievalPage(0, [2]int64{1, -2}), false},
		{"overflow", retrievalPage(0, [2]int64{1, math.MaxInt64}), false},
	}
	malformed := retrievalPage(0, [2]int64{1, 1})
	binary.LittleEndian.PutUint32(malformed, 2)
	tests = append(tests, struct {
		name string
		page []byte
		more bool
	}{"truncated entries", malformed, false})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readRetrievalExtents(context.Background(), 4096, func(int64) ([]byte, bool, error) {
				return tt.page, tt.more, nil
			})
			if err == nil {
				t.Fatal("accepted incomplete or invalid retrieval pointer response")
			}
		})
	}
}

func TestReadRetrievalExtentsRejectsEmptyPageAfterPartial(t *testing.T) {
	_, err := readRetrievalExtents(context.Background(), 4096, func(start int64) ([]byte, bool, error) {
		if start == 0 {
			return retrievalPage(0, [2]int64{2, 10}), true, nil
		}
		return retrievalPage(start), false, nil
	})
	if err == nil {
		t.Fatal("accepted empty final page after an incomplete page")
	}
}
