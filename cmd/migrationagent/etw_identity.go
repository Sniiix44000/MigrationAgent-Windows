package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const etwIdentitySource = "pinned-physical-handle/IOCTL_STORAGE_GET_DEVICE_NUMBER/CM_Register_Notification"

type etwDeviceIdentity struct {
	DeviceType uint32 `json:"deviceType"`
	DiskNumber uint32 `json:"diskNumber"`
	DiskSize   int64  `json:"diskSize"`
	DiskGUID   string `json:"diskGuid"`
}

type etwIdentityNotification struct {
	Action      uint32 `json:"action"`
	ObservedUTC string `json:"observedUtc"`
	EventGUID   string `json:"eventGuid,omitempty"`
}

type etwIdentityWatchReport struct {
	Version       int                       `json:"version"`
	Source        string                    `json:"source"`
	Phase         string                    `json:"phase"`
	DiskID        string                    `json:"diskId"`
	ComputerName  string                    `json:"computerName"`
	StartedUTC    string                    `json:"startedUtc"`
	CompletedUTC  string                    `json:"completedUtc,omitempty"`
	Initial       etwDeviceIdentity         `json:"initial"`
	Final         etwDeviceIdentity         `json:"final"`
	Notifications uint64                    `json:"notifications"`
	Events        []etwIdentityNotification `json:"events,omitempty"`
	Unregistered  bool                      `json:"unregistered"`
	Error         string                    `json:"error,omitempty"`
}

type etwIdentityMonitor interface {
	Initial() etwDeviceIdentity
	Close() (etwDeviceIdentity, uint64, []etwIdentityNotification, bool, error)
}

func canonicalETWDiskGUID(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		value = value[1 : len(value)-1]
	}
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return "", errors.New("invalid GPT disk GUID")
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	if err != nil || len(decoded) != 16 {
		return "", errors.New("invalid GPT disk GUID")
	}
	var nonzero byte
	for _, v := range decoded {
		nonzero |= v
	}
	if nonzero == 0 {
		return "", errors.New("empty GPT disk GUID")
	}
	return "{" + value + "}", nil
}

func validateETWDeviceIdentity(actual etwDeviceIdentity, number uint32, size int64, guid string) error {
	got, e1 := canonicalETWDiskGUID(actual.DiskGUID)
	expected, e2 := canonicalETWDiskGUID(guid)
	if actual.DeviceType != 7 || actual.DiskNumber != number || actual.DiskSize != size || size <= 0 || e1 != nil || e2 != nil || got != expected {
		return errors.New("physical handle identity does not match the selected disk number, size and GPT GUID")
	}
	return nil
}

func writeETWIdentityReport(path string, report etwIdentityWatchReport) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".identity-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	err = json.NewEncoder(file).Encode(report)
	err = errors.Join(err, file.Sync(), file.Close())
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

func runETWIdentityWatch(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("etw-identity-watch", flag.ContinueOnError)
	flags.SetOutput(stderr)
	number := flags.Int64("disk-number", -1, "expected physical disk number")
	size := flags.Int64("disk-size", 0, "expected physical disk size")
	guid := flags.String("disk-guid", "", "expected GPT disk GUID")
	id := flags.String("disk-id", "", "storage inventory disk ID")
	output := flags.String("output", "", "new observer JSON path")
	stop := flags.String("stop-file", "", "new file created by the collector after stopping ETW")
	limit := flags.Duration("timeout", 15*time.Minute, "maximum observation duration (at most one hour)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	_, guidErr := canonicalETWDiskGUID(*guid)
	if flags.NArg() != 0 || *number < 0 || *number > int64(^uint32(0)) || *size <= 0 || *id == "" || guidErr != nil || *output == "" || *stop == "" || *limit <= 0 || *limit > time.Hour {
		flags.Usage()
		return 2
	}
	outputPath, e1 := filepath.Abs(*output)
	stopPath, e2 := filepath.Abs(*stop)
	if e1 != nil || e2 != nil || strings.EqualFold(outputPath, stopPath) {
		fmt.Fprintln(stderr, "migrationagent: observer output and stop file must be distinct")
		return 2
	}
	if _, err := os.Lstat(stopPath); !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, "migrationagent: observer stop file already exists or is inaccessible")
		return 1
	}
	file, err := os.OpenFile(outputPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	if err = file.Close(); err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	hostname, hostErr := os.Hostname()
	if hostErr != nil {
		fmt.Fprintln(stderr, "migrationagent:", hostErr)
		return 1
	}
	report := etwIdentityWatchReport{Version: 1, Source: etwIdentitySource, Phase: "failed", DiskID: *id, ComputerName: hostname}
	monitor, err := startETWIdentityMonitor(uint32(*number))
	if err == nil {
		report.StartedUTC = time.Now().UTC().Format(time.RFC3339Nano)
		report.Initial = monitor.Initial()
		err = validateETWDeviceIdentity(report.Initial, uint32(*number), *size, *guid)
		if err == nil {
			report.Phase = "watching"
			err = writeETWIdentityReport(outputPath, report)
			if err == nil {
				err = waitETWIdentityStop(ctx, stopPath, *limit)
			}
		}
		var closeErr error
		report.Final, report.Notifications, report.Events, report.Unregistered, closeErr = monitor.Close()
		report.CompletedUTC = time.Now().UTC().Format(time.RFC3339Nano)
		err = errors.Join(err, closeErr, validateETWDeviceIdentity(report.Final, uint32(*number), *size, *guid))
		if report.Notifications != 0 {
			err = errors.Join(err, errors.New("disk PnP notification invalidated the observed device lifetime"))
		}
	}
	report.Phase = "completed"
	if err != nil {
		report.Phase = "failed"
		report.Error = err.Error()
	}
	if writeErr := writeETWIdentityReport(outputPath, report); writeErr != nil {
		fmt.Fprintln(stderr, "migrationagent:", writeErr)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "migrationagent:", err)
		return 1
	}
	return 0
}

func waitETWIdentityStop(ctx context.Context, path string, limit time.Duration) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("disk identity observer timed out before collector stop")
		case <-ticker.C:
			info, err := os.Lstat(path)
			if err == nil {
				if !info.Mode().IsRegular() {
					return errors.New("observer stop path is not a regular file")
				}
				return nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
}
