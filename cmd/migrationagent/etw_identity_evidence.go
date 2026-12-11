package main

import (
	"errors"
	"strings"
	"time"
)

func validateETWIdentityWatch(w etwIdentityWatchReport, e etwCaptureEvidence, m etwQualificationMap) error {
	if w.Version != 1 || w.Source != etwIdentitySource || w.Phase != "completed" || !w.Unregistered || w.Error != "" || w.Notifications != 0 || len(w.Events) != 0 {
		return errors.New("observer did not finish cleanly without device notifications")
	}
	if m.DiskNumber == nil || m.ComputerName == "" || !strings.EqualFold(w.ComputerName, e.ComputerName) || !strings.EqualFold(w.ComputerName, m.ComputerName) || !strings.EqualFold(w.DiskID, m.DiskID) {
		return errors.New("observer host or disk number is not bound to the exported event scope")
	}
	guid, err := canonicalETWDiskGUID(w.Initial.DiskGUID)
	if err != nil {
		return err
	}
	if err := validateETWDeviceIdentity(w.Initial, *m.DiskNumber, m.DiskSize, guid); err != nil {
		return err
	}
	if err := validateETWDeviceIdentity(w.Final, *m.DiskNumber, m.DiskSize, guid); err != nil {
		return err
	}
	if len(e.Observations) != 6 {
		return errors.New("observer lacks the six inventory observations")
	}
	for _, observation := range e.Observations {
		observed, err := canonicalETWDiskGUID(observation.DiskGUID)
		if err != nil || observed != guid || observation.DiskNumber == nil || *observation.DiskNumber != int64(*m.DiskNumber) {
			return errors.New("inventory observations disagree with the physical handle")
		}
	}
	if m.TraceHeader == nil || validateETWTraceMetadata(*m.TraceHeader) != nil {
		return errors.New("observer has no finalized native trace interval")
	}
	start, e1 := time.Parse(time.RFC3339Nano, w.StartedUTC)
	end, e2 := time.Parse(time.RFC3339Nano, w.CompletedUTC)
	traceStart, _ := time.Parse(time.RFC3339Nano, m.TraceHeader.StartUTC)
	traceEnd, _ := time.Parse(time.RFC3339Nano, m.TraceHeader.EndUTC)
	if e1 != nil || e2 != nil || !start.Before(end) || start.After(traceStart) || end.Before(traceEnd) {
		return errors.New("physical handle observation does not enclose the entire native trace")
	}
	return nil
}
