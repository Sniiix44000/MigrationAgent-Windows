//go:build !windows

package inventory

import (
	"context"
	"io"
)

type localProvider struct{}

func NewLocalProvider(io.Writer) Provider {
	return localProvider{}
}

func (localProvider) Collect(context.Context) (Inventory, error) {
	return Inventory{}, ErrUnsupported
}
