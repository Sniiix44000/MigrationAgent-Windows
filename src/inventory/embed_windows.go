// Package inventoryscript embeds the same collector used by the standalone PowerShell entry point.
package inventoryscript

import _ "embed"

//go:embed inventory.ps1
var Source string
