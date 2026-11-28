package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
)

func runCaptureSystem(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("capture-system", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("output", "", "new RAW disk image or partition delta on a separate local disk")
	base := flags.String("base", "", "previous verified RAW system disk image, to capture a partition delta")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *output == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if err := captureSystem(ctx, stdout, stderr, *output, *base); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}
