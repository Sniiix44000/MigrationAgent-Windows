package blockreader

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
)

func bitmapPage(start, total int64, data ...byte) []byte {
	page := make([]byte, 16+len(data))
	binary.LittleEndian.PutUint64(page, uint64(start))
	binary.LittleEndian.PutUint64(page[8:], uint64(total-start))
	copy(page[16:], data)
	return page
}

func TestAllocationBitmapPagesRetainRoundedOverlap(t *testing.T) {
	calls := 0
	got, err := readAllocationBitmapPages(context.Background(), 25, func(start int64) ([]byte, bool, error) {
		calls++
		switch start {
		case 0:
			return bitmapPage(0, 25, 1, 2), true, nil
		case 16:
			return bitmapPage(8, 25, 2, 3, 1), false, nil
		default:
			t.Fatalf("unexpected starting LCN %d", start)
			return nil, false, nil
		}
	})
	if err != nil || calls != 2 || !bytes.Equal(got, []byte{1, 2, 3, 1}) {
		t.Fatalf("bitmap=%v calls=%d err=%v", got, calls, err)
	}
}

func TestAllocationBitmapRejectsIncompleteAndInconsistentPages(t *testing.T) {
	for _, test := range []struct {
		name   string
		second []byte
		more   bool
	}{
		{"short", []byte{0}, false},
		{"gap", bitmapPage(24, 32, 1), false},
		{"unaligned", bitmapPage(15, 32, 1, 2), false},
		{"wrong cluster count", bitmapPage(16, 40, 1, 2), false},
		{"overlap changed", bitmapPage(8, 32, 9, 3, 4), false},
		{"no progress", bitmapPage(0, 32, 1, 2), true},
		{"truncated success", bitmapPage(16, 32, 3), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := readAllocationBitmapPages(context.Background(), 32, func(start int64) ([]byte, bool, error) {
				if start == 0 {
					return bitmapPage(0, 32, 1, 2), true, nil
				}
				return test.second, test.more, nil
			})
			if err == nil {
				t.Fatal("invalid bitmap page accepted")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readAllocationBitmapPages(ctx, 1, func(int64) ([]byte, bool, error) { t.Fatal("read after cancellation"); return nil, false, nil }); err == nil {
		t.Fatal("cancellation ignored")
	}
	if _, err := readAllocationBitmapPages(context.Background(), -1, nil); err == nil {
		t.Fatal("negative cluster count accepted")
	}
}
