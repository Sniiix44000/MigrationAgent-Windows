package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"migrationagent-windows/internal/winps"
)

func exportETWEvents(ctx context.Context, etlPath, xmlPath string) error {
	trace, err := filepath.Abs(etlPath)
	if err != nil {
		return err
	}
	destination, err := filepath.Abs(xmlPath)
	if err != nil {
		return err
	}
	// Scripts go through stdin, with literal-quoted paths. No execution policy
	// change or shell interpolation of file names is required.
	script := "$trace = '" + strings.ReplaceAll(trace, "'", "''") + "'\n" +
		"$destination = '" + strings.ReplaceAll(destination, "'", "''") + "'\n" + `
$ErrorActionPreference = 'Stop'
try {
    $writer = [IO.StreamWriter]::new($destination, $false, [Text.UTF8Encoding]::new($false))
    try {
        $writer.WriteLine('<Events>')
        # Enumerate the ETL directly. Pre-filtering by XPath may miss events;
        # tracerpt's generic XML shifted every timestamp by 60 s in our traces.
        Get-WinEvent -Path ([WildcardPattern]::Escape($trace)) -Oldest -ErrorAction Stop | ForEach-Object {
            try { $writer.WriteLine($_.ToXml()) }
            finally { $_.Dispose() }
        }
        $writer.WriteLine('</Events>')
    } finally { $writer.Dispose() }
} catch {
    [Console]::Error.WriteLine($_.Exception.Message)
    exit 1
}
`
	var diagnostic bytes.Buffer
	if _, err := winps.Run(ctx, script, &diagnostic); err != nil {
		return fmt.Errorf("Get-WinEvent ETL export failed: %w: %s", err, strings.TrimSpace(diagnostic.String()))
	}
	return nil
}
