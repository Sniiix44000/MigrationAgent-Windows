package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"migrationagent-windows/internal/replication"
	"migrationagent-windows/internal/systemdisk"
)

type cbtDeltaInput struct {
	base, source, sourceImage, mapping, finalSnapshot, output string
	baseHash, mapHash                                         [sha256.Size]byte
	finalHash                                                 *[sha256.Size]byte
	baseCheckpoint, finalCheckpoint                           string
}

func runCBTDelta(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var input cbtDeltaInput
	flags := flag.NewFlagSet("gpt-delta-cbt", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&input.base, "base", "", "verified base RAW disk image")
	flags.StringVar(&input.source, "source", "", "offline Linux block device in read-only mode")
	flags.StringVar(&input.sourceImage, "source-image", "", "RAW image of the exact final source")
	flags.StringVar(&input.mapping, "cbt-map", "", "disk changed block map")
	flags.StringVar(&input.finalSnapshot, "final-snapshot", "", "snapshot identifier from the source export")
	flags.StringVar(&input.baseCheckpoint, "base-checkpoint", "", "Windows filter checkpoint associated with the base")
	flags.StringVar(&input.finalCheckpoint, "final-checkpoint", "", "Windows filter checkpoint committed at shutdown")
	flags.StringVar(&input.output, "output", "", "new whole-disk delta file")
	baseSHA := flags.String("base-sha256", "", "trusted SHA-256 of the verified base")
	mapSHA := flags.String("cbt-map-sha256", "", "trusted SHA-256 of the changed block map")
	finalSHA := flags.String("expected-source-sha256", "", "independent whole-disk SHA-256 for qualification")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	base, baseErr := directSHA256(*baseSHA)
	mapping, mapErr := directSHA256(*mapSHA)
	final, finalErr := directSHA256(*finalSHA)
	vmware := input.finalSnapshot != "" && input.baseCheckpoint == "" && input.finalCheckpoint == ""
	windows := input.finalSnapshot == "" && input.baseCheckpoint != "" && input.finalCheckpoint != "" && final != nil
	if flags.NArg() != 0 || input.base == "" || input.mapping == "" || input.output == "" ||
		(!vmware && !windows) || (input.source == "") == (input.sourceImage == "") ||
		baseErr != nil || mapErr != nil || finalErr != nil || base == nil || mapping == nil {
		flags.Usage()
		return 2
	}
	input.baseHash, input.mapHash, input.finalHash = *base, *mapping, final
	result, err := makeCBTDelta(ctx, input)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(result)
	}
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent CBT:", err)
		return 1
	}
	return 0
}

func makeCBTDelta(ctx context.Context, input cbtDeltaInput) (replication.VerifiedDelta, error) {
	var result replication.VerifiedDelta
	mapping, err := readCBTMap(input)
	if err != nil {
		return result, err
	}
	base, err := openImage(input.base)
	if err != nil {
		return result, err
	}
	defer base.Close()
	var source *localImage
	if input.source != "" {
		source, err = openOfflineSource(input.source, mapping.SectorSize)
	} else {
		source, err = openImage(input.sourceImage)
	}
	if err != nil {
		return result, err
	}
	defer source.Close()
	baseLayout, err := systemdisk.ReadLayout(base, mapping.SectorSize)
	if err != nil {
		return result, fmt.Errorf("read CBT base GPT: %w", err)
	}
	finalLayout, err := systemdisk.ReadLayout(source, mapping.SectorSize)
	if err != nil {
		return result, fmt.Errorf("read CBT source GPT: %w", err)
	}
	if err := systemdisk.CompareDiskIdentity(baseLayout, finalLayout); err != nil {
		return result, err
	}
	if mapping.Provider == replication.WindowsCBTProvider {
		guid := finalLayout.DiskGUID()
		if !strings.EqualFold(mapping.DiskID, hex.EncodeToString(guid[:])) {
			return result, errors.New("Windows CBT map is for a different GPT disk; full scan required")
		}
	}
	err = publishFile(input.output, func(file *os.File) error {
		var err error
		result, err = replication.DeltaFromCBT(ctx, file, base, source, mapping, input.baseHash)
		if err != nil {
			return err
		}
		hash, err := directSHA256(result.FinalSHA256)
		if err != nil {
			return err
		}
		if input.finalHash != nil && *hash != *input.finalHash {
			return errors.New("CBT result differs from the independent source SHA-256; full scan required")
		}
		return nil
	})
	return result, err
}

func readCBTMap(input cbtDeltaInput) (replication.CBTMap, error) {
	var mapping replication.CBTMap
	file, err := openImage(input.mapping)
	if err != nil {
		return mapping, err
	}
	defer file.Close()
	const maxMap = 64 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxMap+1))
	if err != nil {
		return mapping, err
	}
	if len(data) > maxMap || sha256.Sum256(data) != input.mapHash {
		return mapping, errors.New("CBT map SHA-256 mismatch or map too large; full scan required")
	}
	reader := json.NewDecoder(bytes.NewReader(data))
	reader.DisallowUnknownFields()
	if err := reader.Decode(&mapping); err != nil {
		return mapping, err
	}
	if err := reader.Decode(new(any)); err != io.EOF {
		return mapping, errors.New("unexpected data after CBT map")
	}
	hash, err := directSHA256(mapping.BaseSHA256)
	if err != nil || hash == nil || *hash != input.baseHash {
		return mapping, errors.New("CBT map does not match the verified base; full scan required")
	}
	switch mapping.Provider {
	case "vmware":
		if input.finalSnapshot == "" || mapping.FinalSnapshot != input.finalSnapshot {
			return mapping, errors.New("CBT map does not match the VMware source snapshot; full scan required")
		}
	case replication.WindowsCBTProvider:
		if input.finalHash == nil || input.baseCheckpoint == "" || input.finalCheckpoint == "" ||
			mapping.Windows == nil || mapping.Windows.Base != input.baseCheckpoint || mapping.Windows.Final != input.finalCheckpoint {
			return mapping, errors.New("Windows CBT checkpoints or independent source hash unavailable; full scan required")
		}
	default:
		return mapping, errors.New("unsupported CBT provider")
	}
	if mapping.SectorSize != 512 && mapping.SectorSize != 4096 {
		return mapping, errors.New("unsupported CBT sector size")
	}
	return mapping, nil
}
