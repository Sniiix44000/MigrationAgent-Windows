package replication

import (
	"encoding/binary"
	"reflect"
	"testing"
)

func journalRecord(version uint16, length int, id uint64, reasonOffset int, reason uint32) []byte {
	b := make([]byte, length)
	binary.LittleEndian.PutUint32(b, uint32(length))
	binary.LittleEndian.PutUint16(b[4:], version)
	if length >= 16 {
		binary.LittleEndian.PutUint64(b[8:], id)
	}
	if reasonOffset > 0 {
		binary.LittleEndian.PutUint32(b[reasonOffset:], reason)
	}
	return b
}

func TestAppendUSNRecordsCountsUnsupportedVersions(t *testing.T) {
	var records []byte
	records = append(records, journalRecord(2, 60, 42, 40, 0x80000001)...)
	records = append(records, journalRecord(2, 60, 42, 40, 1)...)
	records = append(records, journalRecord(3, 76, 43, 56, 1)...)
	records = append(records, journalRecord(4, 64, 44, 48, 2)...)
	records = append(records, journalRecord(99, 8, 0, 0, 0)...)
	report := USNReport{Reasons: map[string]int64{}}
	if err := appendUSNRecords(records, &report, make(map[uint64]bool)); err != nil {
		t.Fatal(err)
	}
	if report.Records != 5 || report.UnsupportedRecords != 3 || !reflect.DeepEqual(report.FileReferences, []uint64{42}) || report.Reasons["dataOverwrite"] != 3 || report.Reasons["dataExtend"] != 1 || report.Reasons["close"] != 1 {
		t.Fatalf("unexpected journal summary: %+v", report)
	}
}

func TestAppendUSNRecordsRejectsTruncation(t *testing.T) {
	for _, record := range [][]byte{
		{1, 2, 3},
		journalRecord(2, 59, 0, 0, 0),
		journalRecord(3, 75, 0, 0, 0),
		journalRecord(4, 63, 0, 0, 0),
		append(journalRecord(2, 60, 1, 40, 1), 0),
	} {
		report := USNReport{Reasons: map[string]int64{}}
		if err := appendUSNRecords(record, &report, make(map[uint64]bool)); err == nil {
			t.Fatalf("accepted truncated journal record: %x", record)
		}
	}
}
