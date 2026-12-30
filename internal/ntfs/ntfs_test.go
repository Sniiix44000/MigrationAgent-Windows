package ntfs

import (
	"encoding/binary"
	"testing"
)

func TestParseAttributeUnnamedResident(t *testing.T) {
	data := make([]byte, 32)
	binary.LittleEndian.PutUint32(data[16:20], 3)
	binary.LittleEndian.PutUint16(data[20:22], 24)
	copy(data[24:], "abc")

	attr, err := parseAttribute(data, attrData, 100)
	if err != nil {
		t.Fatal(err)
	}
	if attr.Name != "" || attr.NonResident || string(attr.resident) != "abc" {
		t.Fatalf("unexpected attribute: %+v", attr)
	}

	data[9] = 1
	if _, err := parseAttribute(data, attrData, 100); err == nil {
		t.Fatal("accepted a named attribute with a name offset inside the header")
	}
}

func TestParseAttributeEmptyNonResident(t *testing.T) {
	for _, test := range []struct {
		name          string
		runlistOffset uint16
		firstRunByte  byte
		realSize      uint64
		startVCN      uint64
		wantError     bool
	}{
		{name: "empty stream", runlistOffset: 64},
		{name: "runlist inside header", runlistOffset: 63, wantError: true},
		{name: "runlist outside attribute", runlistOffset: 72, wantError: true},
		{name: "mapped run", runlistOffset: 64, firstRunByte: 0x11, wantError: true},
		{name: "nonempty stream", runlistOffset: 64, realSize: 1, wantError: true},
		{name: "extension segment", runlistOffset: 64, startVCN: 1, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := make([]byte, 72)
			data[8] = 1
			binary.LittleEndian.PutUint64(data[16:24], test.startVCN)
			binary.LittleEndian.PutUint64(data[24:32], ^uint64(0))
			binary.LittleEndian.PutUint16(data[32:34], test.runlistOffset)
			binary.LittleEndian.PutUint64(data[48:56], test.realSize)
			data[64] = test.firstRunByte

			attr, err := parseAttribute(data, attrData, 100)
			if (err != nil) != test.wantError {
				t.Fatalf("parseAttribute error = %v, wantError = %v", err, test.wantError)
			}
			if err == nil && (!attr.NonResident || attr.LastVCN != -1 || len(attr.Runs) != 0) {
				t.Fatalf("unexpected empty stream: %+v", attr)
			}
		})
	}
}

func TestParseRecordAllowsZeroNumberOnlyInInactiveSlot(t *testing.T) {
	const slot = 16
	data := make([]byte, 1024)
	copy(data, "FILE")
	binary.LittleEndian.PutUint16(data[4:6], 48)
	binary.LittleEndian.PutUint16(data[6:8], 3)
	binary.LittleEndian.PutUint16(data[20:22], 56)
	binary.LittleEndian.PutUint32(data[24:28], 64)
	binary.LittleEndian.PutUint32(data[28:32], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[56:60], attrEnd)
	for _, offset := range []int{48, 510, 1022} {
		binary.LittleEndian.PutUint16(data[offset:offset+2], 1)
	}

	record, err := parseRecord(data, slot, 512, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if record.inUse || record.number != slot {
		t.Fatalf("incorrect inactive slot identity: %+v", record)
	}

	binary.LittleEndian.PutUint16(data[22:24], recordFlagInUse)
	if _, err := parseRecord(data, slot, 512, 1024); err == nil {
		t.Fatal("accepted a zero record number in an active slot")
	}

	binary.LittleEndian.PutUint16(data[22:24], 0)
	binary.LittleEndian.PutUint32(data[44:48], slot+1)
	if _, err := parseRecord(data, slot, 512, 1024); err == nil {
		t.Fatal("accepted a nonzero mismatched record number in an inactive slot")
	}
}
