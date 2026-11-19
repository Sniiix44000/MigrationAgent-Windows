package inventory

import (
	"context"
	"io"

	"migrationagent-windows/internal/winps"
	inventoryscript "migrationagent-windows/src/inventory"
)

type localProvider struct {
	diagnostics io.Writer
}

func NewLocalProvider(diagnostics io.Writer) Provider {
	return localProvider{diagnostics: diagnostics}
}

func (p localProvider) Collect(ctx context.Context) (Inventory, error) {
	return collect(ctx, func(ctx context.Context) ([]byte, error) {
		return winps.Run(ctx, inventoryscript.Source+"\nexit (Invoke-MigrationInventoryCli)\n", p.diagnostics)
	})
}
