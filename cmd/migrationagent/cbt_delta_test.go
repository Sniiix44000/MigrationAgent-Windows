package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"

	"migrationagent-windows/internal/replication"
)

func cbtGPTFixture() []byte {
	const sector = 512
	const sectors = 128
	disk := make([]byte, sectors*sector)
	disk[450], disk[510], disk[511] = 0xee, 0x55, 0xaa
	binary.LittleEndian.PutUint32(disk[454:], 1)
	binary.LittleEndian.PutUint32(disk[458:], 0xffffffff)
	table := make([]byte, 512)
	types := []string{
		"28732ac11ff8d211ba4b00a0c93ec93b",
		"16e3c9e35c0bb84d817df92df00215ae",
		"a2a0d0ebe5b9334487c068b6b72699c7",
		"a4bb94ded106404da16abfd50179d6ac",
	}
	for i, typeGUID := range types {
		entry := table[i*128:]
		_, _ = hex.Decode(entry[:16], []byte(typeGUID))
		entry[16] = byte(i + 1)
		first := uint64(8 + i*16)
		binary.LittleEndian.PutUint64(entry[32:], first)
		binary.LittleEndian.PutUint64(entry[40:], first+15)
		disk[first*sector] = byte(i + 1)
	}
	for _, placement := range [][3]uint64{{1, 127, 2}, {127, 1, 126}} {
		current, other, tableAt := placement[0], placement[1], placement[2]
		header := disk[current*sector:]
		copy(header, "EFI PART")
		binary.LittleEndian.PutUint32(header[8:], 0x10000)
		binary.LittleEndian.PutUint32(header[12:], 92)
		binary.LittleEndian.PutUint64(header[24:], current)
		binary.LittleEndian.PutUint64(header[32:], other)
		binary.LittleEndian.PutUint64(header[40:], 3)
		binary.LittleEndian.PutUint64(header[48:], 125)
		header[56] = 1
		binary.LittleEndian.PutUint64(header[72:], tableAt)
		binary.LittleEndian.PutUint32(header[80:], 4)
		binary.LittleEndian.PutUint32(header[84:], 128)
		binary.LittleEndian.PutUint32(header[88:], crc32.ChecksumIEEE(table))
		binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		copy(disk[tableAt*sector:], table)
	}
	boot := disk[40*sector:]
	copy(boot[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(boot[11:], sector)
	boot[72], boot[510], boot[511] = 41, 0x55, 0xaa
	return disk
}

func writeCBTFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsCBTDeltaRequiresCompleteCandidateCoverage(t *testing.T) {
	dir := t.TempDir()
	base := cbtGPTFixture()
	current := append([]byte(nil), base...)
	current[20*512+7] ^= 0x5a
	basePath := filepath.Join(dir, "base.raw")
	currentPath := filepath.Join(dir, "current.raw")
	mapPath := filepath.Join(dir, "map.json")
	writeCBTFixture(t, basePath, base)
	writeCBTFixture(t, currentPath, current)

	baseHash := sha256.Sum256(base)
	finalHash := sha256.Sum256(current)
	checkpoint := &replication.WindowsCBTCheckpoint{
		Base: "base-001", Final: "final-002", Continuous: true, CleanShutdown: true,
	}
	makeMap := func(changed []replication.CBTRange) cbtDeltaInput {
		mapping := replication.CBTMap{
			Version: 1, Provider: replication.WindowsCBTProvider,
			DiskID:     "01000000000000000000000000000000",
			BaseSHA256: "", Size: int64(len(base)), SectorSize: 512,
			Pages:   []replication.CBTPage{{CBTRange: replication.CBTRange{Offset: 0, Length: int64(len(base))}, Changed: changed}},
			Windows: checkpoint,
		}
		mapping.BaseSHA256 = hex.EncodeToString(baseHash[:])
		encoded, err := json.Marshal(mapping)
		if err != nil {
			t.Fatal(err)
		}
		writeCBTFixture(t, mapPath, encoded)
		return cbtDeltaInput{
			base: basePath, sourceImage: currentPath, mapping: mapPath,
			baseHash: baseHash, mapHash: sha256.Sum256(encoded), finalHash: &finalHash,
			baseCheckpoint: "base-001", finalCheckpoint: "final-002",
		}
	}

	t.Run("complete map publishes delta", func(t *testing.T) {
		input := makeMap([]replication.CBTRange{{Offset: 20 * 512, Length: 512}})
		input.output = filepath.Join(dir, "complete.delta")
		if _, err := makeCBTDelta(context.Background(), input); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(input.output); err != nil || info.Size() == 0 {
			t.Fatalf("complete delta was not published: info=%v err=%v", info, err)
		}
	})

	t.Run("omitted change rejects and removes delta", func(t *testing.T) {
		input := makeMap([]replication.CBTRange{})
		input.output = filepath.Join(dir, "omitted.delta")
		if _, err := makeCBTDelta(context.Background(), input); err == nil {
			t.Fatal("accepted a CBT map that omitted a changed block")
		}
		if _, err := os.Stat(input.output); !os.IsNotExist(err) {
			t.Fatalf("failed delta left a published file: %v", err)
		}
	})
}
