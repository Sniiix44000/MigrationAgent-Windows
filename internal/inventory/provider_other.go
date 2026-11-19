//go:build !windows

package inventory

import "context"

type localProvider struct{}

func NewLocalProvider() Provider {
	return localProvider{}
}

func (localProvider) Collect(context.Context) (Inventory, error) {
	return Inventory{}, ErrUnsupported
}
