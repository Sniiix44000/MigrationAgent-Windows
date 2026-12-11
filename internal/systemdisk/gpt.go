// Package systemdisk reads offline GPT images and reconstructs their partition layout.
package systemdisk

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sort"
)

type Image interface {
	io.ReaderAt
	Size() int64
}

type Layout struct {
	SectorSize uint32      `json:"sectorSize"`
	DiskBytes  int64       `json:"diskBytes"`
	Partitions []Partition `json:"partitions"`
	metadata   []region
	diskGUID   [16]byte
}

func (layout Layout) DiskGUID() [16]byte { return layout.diskGUID }

type Partition struct {
	Number   int    `json:"number"`
	Kind     string `json:"kind"`
	TypeGUID string `json:"typeGuid"`
	Offset   int64  `json:"offset"`
	Size     int64  `json:"size"`
}

type region struct {
	offset int64
	size   int64
}

type header struct {
	first, last, self, other, tableAt uint64
	count, entrySize                  uint32
	guid                              [16]byte
	table                             []byte
}

const (
	efiType      = "28732ac11ff8d211ba4b00a0c93ec93b"
	msrType      = "16e3c9e35c0bb84d817df92df00215ae"
	basicType    = "a2a0d0ebe5b9334487c068b6b72699c7"
	recoveryType = "a4bb94ded106404da16abfd50179d6ac"
)

func ReadLayout(disk Image, sector uint32) (Layout, error) {
	if sector != 512 && sector != 4096 {
		return Layout{}, errors.New("logical sector size must be 512 or 4096 bytes")
	}
	if disk.Size() < 8*int64(sector) || disk.Size()%int64(sector) != 0 {
		return Layout{}, errors.New("disk image has an invalid size for GPT")
	}
	total := uint64(disk.Size() / int64(sector))
	mbr := make([]byte, sector)
	if err := readAt(disk, mbr, 0); err != nil {
		return Layout{}, err
	}
	protectiveSize := uint32(min(total-1, 0xffffffff))
	mbrSize := binary.LittleEndian.Uint32(mbr[458:462])
	if mbr[510] != 0x55 || mbr[511] != 0xaa || mbr[450] != 0xee ||
		binary.LittleEndian.Uint32(mbr[454:458]) != 1 ||
		(mbrSize != protectiveSize && mbrSize != 0xffffffff) ||
		!bytes.Equal(mbr[462:510], make([]byte, 48)) {
		return Layout{}, errors.New("disk does not have a supported GPT protective MBR")
	}

	primary, err := readHeader(disk, sector, 1, total)
	if err != nil {
		return Layout{}, fmt.Errorf("primary GPT: %w", err)
	}
	backup, err := readHeader(disk, sector, total-1, total)
	if err != nil {
		return Layout{}, fmt.Errorf("backup GPT: %w", err)
	}
	if primary.other != backup.self || backup.other != primary.self ||
		primary.first != backup.first || primary.last != backup.last ||
		primary.guid != backup.guid || primary.count != backup.count || primary.entrySize != backup.entrySize ||
		!bytes.Equal(primary.table, backup.table) {
		return Layout{}, errors.New("primary and backup GPT disagree")
	}
	tableSectors := (uint64(len(primary.table)) + uint64(sector) - 1) / uint64(sector)
	if primary.tableAt <= primary.self || primary.tableAt+tableSectors > primary.first ||
		backup.tableAt <= backup.last || backup.tableAt+tableSectors > backup.self {
		return Layout{}, errors.New("GPT table overlaps the usable region")
	}

	layout := Layout{SectorSize: sector, DiskBytes: disk.Size(), Partitions: make([]Partition, 0), diskGUID: primary.guid}
	layout.metadata = []region{
		{offset: 0, size: 2 * int64(sector)},
		{offset: int64(primary.tableAt) * int64(sector), size: int64(tableSectors) * int64(sector)},
		{offset: int64(backup.tableAt) * int64(sector), size: int64(tableSectors) * int64(sector)},
		{offset: int64(backup.self) * int64(sector), size: int64(sector)},
	}
	ids := make(map[[16]byte]bool)
	for i := 0; i < int(primary.count); i++ {
		entry := primary.table[i*int(primary.entrySize):]
		if ([16]byte)(entry[:16]) == ([16]byte{}) {
			continue
		}
		id := [16]byte(entry[16:32])
		first, last := binary.LittleEndian.Uint64(entry[32:40]), binary.LittleEndian.Uint64(entry[40:48])
		if id == ([16]byte{}) || ids[id] || first < primary.first || last > primary.last || first > last {
			return Layout{}, fmt.Errorf("invalid GPT partition %d", i+1)
		}
		ids[id] = true
		rawType := hex.EncodeToString(entry[:16])
		kind := "other"
		switch rawType {
		case efiType:
			kind = "efi"
		case msrType:
			kind = "msr"
		case basicType:
			kind = "basic-data"
		case recoveryType:
			kind = "recovery"
		}
		typeGUID := fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", binary.LittleEndian.Uint32(entry[:4]),
			binary.LittleEndian.Uint16(entry[4:6]), binary.LittleEndian.Uint16(entry[6:8]), entry[8:10], entry[10:16])
		layout.Partitions = append(layout.Partitions, Partition{
			Number: i + 1, Kind: kind, TypeGUID: typeGUID,
			Offset: int64(first) * int64(sector), Size: int64(last-first+1) * int64(sector),
		})
	}
	sort.Slice(layout.Partitions, func(i, j int) bool { return layout.Partitions[i].Offset < layout.Partitions[j].Offset })
	var previousEnd int64
	for _, p := range layout.Partitions {
		if p.Offset < previousEnd {
			return Layout{}, errors.New("GPT partitions overlap")
		}
		previousEnd = p.Offset + p.Size
	}
	return layout, nil
}

func readHeader(disk Image, sector uint32, lba, total uint64) (header, error) {
	data := make([]byte, sector)
	if err := readAt(disk, data, int64(lba)*int64(sector)); err != nil {
		return header{}, err
	}
	if string(data[:8]) != "EFI PART" || binary.LittleEndian.Uint32(data[8:12]) != 0x10000 {
		return header{}, errors.New("invalid GPT signature or revision")
	}
	headerSize := binary.LittleEndian.Uint32(data[12:16])
	if headerSize < 92 || headerSize > sector {
		return header{}, errors.New("invalid GPT header length")
	}
	expected := binary.LittleEndian.Uint32(data[16:20])
	clear(data[16:20])
	if crc32.ChecksumIEEE(data[:headerSize]) != expected {
		return header{}, errors.New("invalid GPT header checksum")
	}
	h := header{
		self: binary.LittleEndian.Uint64(data[24:32]), other: binary.LittleEndian.Uint64(data[32:40]),
		first: binary.LittleEndian.Uint64(data[40:48]), last: binary.LittleEndian.Uint64(data[48:56]),
		guid: [16]byte(data[56:72]), tableAt: binary.LittleEndian.Uint64(data[72:80]),
		count: binary.LittleEndian.Uint32(data[80:84]), entrySize: binary.LittleEndian.Uint32(data[84:88]),
	}
	if h.self != lba || h.other >= total || h.first <= 1 || h.first > h.last || h.last >= total-1 ||
		h.count == 0 || h.count > 4096 || h.entrySize < 128 || h.entrySize > 4096 || h.entrySize&(h.entrySize-1) != 0 ||
		h.guid == ([16]byte{}) {
		return header{}, errors.New("unsupported GPT geometry")
	}
	tableLen := uint64(h.count) * uint64(h.entrySize)
	sectors := (tableLen + uint64(sector) - 1) / uint64(sector)
	if h.tableAt < 2 || h.tableAt >= total || sectors > total-h.tableAt {
		return header{}, errors.New("GPT table is outside the disk")
	}
	table := make([]byte, sectors*uint64(sector))
	if err := readAt(disk, table, int64(h.tableAt)*int64(sector)); err != nil {
		return header{}, err
	}
	h.table = table[:tableLen]
	if crc32.ChecksumIEEE(h.table) != binary.LittleEndian.Uint32(data[88:92]) {
		return header{}, errors.New("invalid GPT table checksum")
	}
	return h, nil
}

func (l Layout) Partition(number int) (Partition, error) {
	for _, p := range l.Partitions {
		if p.Number == number {
			return p, nil
		}
	}
	return Partition{}, fmt.Errorf("GPT partition %d not found", number)
}

func readAt(image io.ReaderAt, b []byte, offset int64) error {
	n, err := image.ReadAt(b, offset)
	if n != len(b) {
		return fmt.Errorf("read at %d: %w", offset, io.ErrUnexpectedEOF)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read at %d: %w", offset, err)
	}
	return nil
}
