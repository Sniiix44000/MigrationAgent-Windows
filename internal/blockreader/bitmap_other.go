//go:build !windows

package blockreader

import (
	"context"
	"errors"
)

func ReadNTFSAllocationBitmap(ctx context.Context, reader Reader) (NTFSAllocationBitmap, error) {
	return NTFSAllocationBitmap{}, errors.New("snapshot allocation bitmap requires Windows")
}
