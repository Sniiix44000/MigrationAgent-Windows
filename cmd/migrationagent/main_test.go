package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"migrationagent-windows/internal/inventory"
)

type stubProvider struct {
	result inventory.Inventory
	err    error
}

func (p stubProvider) Collect(context.Context) (inventory.Inventory, error) {
	return p.result, p.err
}

func TestRunInventory(t *testing.T) {
	var stdout, stderr bytes.Buffer
	provider := stubProvider{result: inventory.Inventory{Disks: []inventory.Disk{{Number: 7}}}}
	code := run(t.Context(), []string{"inventory"}, &stdout, &stderr, provider)

	var result inventory.Inventory
	if code != 0 || stderr.Len() != 0 || json.Unmarshal(stdout.Bytes(), &result) != nil ||
		len(result.Disks) != 1 || result.Disks[0].Number != 7 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, &stdout, &stderr)
	}
}

func TestRunErrors(t *testing.T) {
	provider := stubProvider{err: errors.New("access denied")}
	for _, tc := range []struct {
		args    []string
		code    int
		message string
	}{
		{nil, 2, "Usage:"},
		{[]string{"inventory", "extra"}, 2, "Usage:"},
		{[]string{"inventory"}, 1, "access denied"},
		{[]string{"gpt-info"}, 2, "Usage of gpt-info"},
		{[]string{"gpt-info", "-disk", "reference.raw", "-target", "/dev/target"}, 2, "Usage of gpt-info"},
		{[]string{"compare-cbt", "-offsets", "1"}, 2, "Usage of compare-cbt"},
		{[]string{"mft-report-offline"}, 2, "Usage of mft-report-offline"},
		{[]string{"mft-diff-offline"}, 2, "Usage of mft-diff-offline"},
		{[]string{"mft-diff-offline", "-base", "base.raw", "-current", "current.raw", "-candidates-only", "-output", "map.json"}, 2, "Usage of mft-diff-offline"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), tc.args, &stdout, &stderr, provider)
		if code != tc.code || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.message) {
			t.Fatalf("args=%v code=%d stdout=%q stderr=%q", tc.args, code, &stdout, &stderr)
		}
	}
}
