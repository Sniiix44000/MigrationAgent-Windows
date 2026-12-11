package systemdisk

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"migrationagent-windows/internal/replication"
)

func TestAssembleGPTReplacesOnlyWindowsVolume(t *testing.T) {
	for _, sector := range []uint32{512, 4096} {
		t.Run(fmtSector(sector), func(t *testing.T) {
			disk := fixture(t, sector)
			source := bytes.NewReader(disk)
			layout, err := ReadLayout(source, sector)
			if err != nil || len(layout.Partitions) != 4 {
				t.Fatalf("layout: %+v, %v", layout, err)
			}
			windows := layout.Partitions[2]
			if windows.Kind != "basic-data" || windows.TypeGUID != "ebd0a0a2-b9e5-4433-87c0-68b6b72699c7" {
				t.Fatalf("unexpected Windows partition %+v", windows)
			}

			extracted := newOutput(t, "extracted.raw")
			if err := Extract(t.Context(), extracted, source, layout, 3); err != nil {
				t.Fatal(err)
			}
			replacement, err := os.ReadFile(extracted.Name())
			if err != nil || !bytes.Equal(replacement, disk[windows.Offset:windows.Offset+windows.Size]) {
				t.Fatalf("partition extraction mismatch: %v", err)
			}
			replacement[sector] = 90
			replacement[2*sector] = 91
			replacement[4*sector] = 92
			out := newOutput(t, "reconstructed.raw")
			if err := Assemble(t.Context(), out, source, layout, 3, bytes.NewReader(replacement)); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out.Name())
			if err != nil {
				t.Fatal(err)
			}
			expected := bytes.Clone(disk)
			copy(expected[windows.Offset:windows.Offset+windows.Size], replacement)
			if !bytes.Equal(data, expected) {
				t.Fatal("reassembled disk differs outside the requested replacement")
			}
			if _, err := ReadLayout(bytes.NewReader(data), sector); err != nil {
				t.Fatal(err)
			}
			delta := newOutput(t, "windows.delta")
			stats, err := Delta(t.Context(), delta, source, layout, 3, bytes.NewReader(replacement))
			if err != nil || stats.ChangedBlocks != 1 {
				t.Fatalf("partition delta: %+v, %v", stats, err)
			}
			patch, err := os.ReadFile(delta.Name())
			if err != nil {
				t.Fatal(err)
			}
			final := newOutput(t, "applied.raw")
			if err := Apply(t.Context(), final, source, layout, 3, bytes.NewReader(patch)); err != nil {
				t.Fatal(err)
			}
			data, err = os.ReadFile(final.Name())
			if err != nil || !bytes.Equal(data, expected) {
				t.Fatalf("applying delta produced a different full disk: %v", err)
			}
			if hash, err := PartitionSHA256(t.Context(), bytes.NewReader(data), layout, 3); err != nil || hash != sha256.Sum256(replacement) {
				t.Fatalf("generation partition hash: %x, %v", hash, err)
			}
			if err := Apply(t.Context(), newOutput(t, "bad-delta.raw"), source, layout, 3,
				bytes.NewReader(patch[:len(patch)-1])); err == nil {
				t.Fatal("accepted an incomplete partition delta")
			}

			direct := newOutput(t, "direct.raw")
			if _, err := direct.Write(disk); err != nil {
				t.Fatal(err)
			}
			target := sizeKnownFile{direct, int64(len(disk))}
			baseHash := sha256.Sum256(disk[windows.Offset : windows.Offset+windows.Size])
			finalHash := sha256.Sum256(replacement)
			rehearsalHashes := DirectHashes{Final: &finalHash, Target: &baseHash}
			checkSource := &countedImage{Image: source}
			statsBefore, err := CheckDirect(t.Context(), target, checkSource, sector, 3, bytes.NewReader(patch), rehearsalHashes)
			if err != nil || statsBefore.PendingBytes != int64(3*sector) || statsBefore.WrittenBytes != 0 ||
				statsBefore.DeltaBytes != int64(len(patch)) || statsBefore.VerifiedSHA256 != "" {
				t.Fatalf("direct preflight: %+v, %v", statsBefore, err)
			}
			data, err = os.ReadFile(direct.Name())
			if err != nil || !bytes.Equal(data, disk) {
				t.Fatalf("check modified the target: %v", err)
			}
			wrongHash := [32]byte{1}
			if stats, err := ApplyDirect(t.Context(), target, source, sector, 3, bytes.NewReader(patch), DirectHashes{Final: &wrongHash}); err == nil ||
				!strings.Contains(err.Error(), "expected partition SHA-256") || stats.WrittenBytes != 0 {
				t.Fatalf("incorrect hash entered the write phase: %+v, %v", stats, err)
			}
			if data, err := os.ReadFile(direct.Name()); err != nil || !bytes.Equal(data, disk) {
				t.Fatalf("hash rejection modified the target: %v", err)
			}
			failed := partialWriteTarget{target, int(sector)}
			if stats, err := ApplyDirect(t.Context(), failed, source, sector, 3, bytes.NewReader(patch), DirectHashes{}); !errors.Is(err, io.ErrShortWrite) ||
				stats.WrittenBytes != int64(sector) {
				t.Fatalf("expected partial write: %+v, %v", stats, err)
			}
			partial := bytes.Clone(disk)
			partial[windows.Offset+int64(sector)] = 90
			if stats, err := ApplyDirect(t.Context(), target, source, sector, 3, bytes.NewReader(patch), rehearsalHashes); !errors.Is(err, ErrUnexpectedTargetSHA256) ||
				stats.WrittenBytes != 0 {
				t.Fatalf("rehearsal accepted a partially updated target: %+v, %v", stats, err)
			}
			if _, err := ApplyDirect(t.Context(), target, source, sector, 3, bytes.NewReader(patch[:len(patch)-1]), DirectHashes{}); err == nil {
				t.Fatal("direct apply accepted an incomplete partition delta")
			}
			data, err = os.ReadFile(direct.Name())
			if err != nil || !bytes.Equal(data, partial) {
				t.Fatalf("failed preflight modified the target: %v", err)
			}
			applySource := &countedImage{Image: source}
			if stats, err := ApplyDirect(t.Context(), target, applySource, sector, 3, bytes.NewReader(patch), DirectHashes{}); err != nil ||
				stats.PendingBytes != int64(2*sector) || stats.WrittenBytes != int64(2*sector) || len(stats.VerifiedSHA256) != 64 {
				t.Fatalf("resumed apply: %+v, %v", stats, err)
			}
			if applySource.readBytes != checkSource.readBytes {
				t.Fatalf("application reread the reference: check read %d bytes, apply read %d", checkSource.readBytes, applySource.readBytes)
			}
			data, err = os.ReadFile(direct.Name())
			if err != nil || !bytes.Equal(data, expected) {
				t.Fatalf("direct apply did not reconstruct the expected disk: %v", err)
			}
			if stats, err := ApplyDirect(t.Context(), target, source, sector, 3, bytes.NewReader(patch), DirectHashes{}); err != nil ||
				stats.PendingBytes != 0 || stats.WrittenBytes != 0 || len(stats.VerifiedSHA256) != 64 {
				t.Fatalf("retry on fully updated target: %+v, %v", stats, err)
			}
			if stats, err := CheckDirect(t.Context(), target, source, sector, 3, bytes.NewReader(patch), DirectHashes{}); err != nil ||
				stats.PendingBytes != 0 || len(stats.VerifiedSHA256) != 64 {
				t.Fatalf("read-only check did not attest the final partition: %+v, %v", stats, err)
			}
			if _, err := direct.WriteAt(disk, 0); err != nil {
				t.Fatal(err)
			}
			if stats, err := ApplyDirect(t.Context(), target, source, sector, 3, bytes.NewReader(patch), rehearsalHashes); err != nil ||
				stats.WrittenBytes != int64(3*sector) || stats.VerifiedSHA256 != hex.EncodeToString(finalHash[:]) {
				t.Fatalf("rehearsal did not replay the full delta from the original target: %+v, %v", stats, err)
			}

			replacement[72]++
			if err := Assemble(t.Context(), newOutput(t, "wrong.raw"), source, layout, 3, bytes.NewReader(replacement)); err == nil ||
				!strings.Contains(err.Error(), "serial") {
				t.Fatalf("accepted another NTFS volume: %v", err)
			}
		})
	}
}

type sizeKnownFile struct {
	*os.File
	size int64
}

type countedImage struct {
	Image
	readBytes int64
}

func (image *countedImage) ReadAt(data []byte, offset int64) (int, error) {
	n, err := image.Image.ReadAt(data, offset)
	image.readBytes += int64(n)
	return n, err
}

func (f sizeKnownFile) Size() int64 { return f.size }

type partialWriteTarget struct {
	sizeKnownFile
	limit int
}

func (target partialWriteTarget) WriteAt(data []byte, offset int64) (int, error) {
	n, err := target.sizeKnownFile.WriteAt(data[:target.limit], offset)
	if err != nil {
		return n, err
	}
	return n, io.ErrShortWrite
}

func TestOfflineWholeDiskDelta(t *testing.T) {
	const sector = 4096
	baseData := fixture(t, sector)
	base := bytes.NewReader(baseData)
	baseHash := sha256.Sum256(baseData)
	layout, err := ReadLayout(base, sector)
	if err != nil {
		t.Fatal(err)
	}
	finalData := bytes.Clone(baseData)
	finalData[layout.Partitions[0].Offset+sector] ^= 0x55 // EFI data
	finalData[3*sector] ^= 0x55                           // outside all partitions
	final := bytes.NewReader(finalData)
	disk := replication.ManifestDisk{GUID: layout.DiskGUID(), SectorSize: sector}
	var manifest bytes.Buffer
	manifestHash, err := replication.WriteBlockManifest(t.Context(), &manifest, base, baseHash, disk)
	if err != nil {
		t.Fatal(err)
	}

	reference := newOutput(t, "reference.delta")
	full, err := replication.DeltaVerifiedBase(t.Context(), reference, base, final, baseHash)
	if err != nil {
		t.Fatal(err)
	}
	fast := newOutput(t, "manifest.delta")
	indexed, err := replication.DeltaFromManifest(t.Context(), fast, final, bytes.NewReader(manifest.Bytes()), baseHash, manifestHash, disk)
	if err != nil {
		t.Fatal(err)
	}
	if full.BaseBytesRead != base.Size() || indexed.BaseBytesRead != 0 || indexed.CurrentBytesRead != final.Size() ||
		full.FinalSHA256 != indexed.FinalSHA256 || indexed.FinalSHA256 != fmt.Sprintf("%x", sha256.Sum256(finalData)) {
		t.Fatalf("unexpected delta results: %+v, %+v", full, indexed)
	}
	var restored bytes.Buffer
	if _, err := fast.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if err := replication.Apply(t.Context(), &restored, base, fast); err != nil || !bytes.Equal(restored.Bytes(), finalData) {
		t.Fatalf("whole disk reconstruction failed: %v", err)
	}
	corrupt := bytes.Clone(manifest.Bytes())
	corrupt[len(corrupt)-1] ^= 1
	if _, err := replication.DeltaFromManifest(t.Context(), newOutput(t, "corrupt.delta"), final, bytes.NewReader(corrupt), baseHash, manifestHash, disk); err == nil {
		t.Fatal("accepted a corrupt manifest")
	}
	disk.GUID[0] ^= 1
	if _, err := replication.DeltaFromManifest(t.Context(), newOutput(t, "other.delta"), final, bytes.NewReader(manifest.Bytes()), baseHash, manifestHash, disk); err == nil {
		t.Fatal("accepted a different GPT disk")
	}
	invalidBaseHash := baseHash
	invalidBaseHash[0] ^= 1
	if _, err := replication.DeltaVerifiedBase(t.Context(), newOutput(t, "wrong-base.delta"), base, final, invalidBaseHash); err == nil {
		t.Fatal("accepted a base that differs from the verified generation")
	}
}

func TestReadLayoutRejectsDamagedBackupGPT(t *testing.T) {
	disk := fixture(t, 512)
	disk[len(disk)-512+16] ^= 0xff
	if _, err := ReadLayout(bytes.NewReader(disk), 512); err == nil || !strings.Contains(err.Error(), "backup GPT") {
		t.Fatalf("damaged backup GPT accepted: %v", err)
	}
}

func newOutput(t *testing.T, name string) *os.File {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return file
}

func fmtSector(sector uint32) string {
	if sector == 4096 {
		return "4K"
	}
	return "512"
}

func fixture(t *testing.T, sector uint32) []byte {
	t.Helper()
	const sectors = 128
	disk := make([]byte, sectors*sector)
	disk[450], disk[510], disk[511] = 0xee, 0x55, 0xaa
	binary.LittleEndian.PutUint32(disk[454:], 1)
	binary.LittleEndian.PutUint32(disk[458:], sectors-1)
	if sector == 512 {
		// Some Windows images use the protective size sentinel on smaller disks.
		binary.LittleEndian.PutUint32(disk[458:], 0xffffffff)
	}
	table := make([]byte, 512)
	for i, kind := range []string{efiType, msrType, basicType, recoveryType} {
		entry := table[i*128:]
		if _, err := hex.Decode(entry[:16], []byte(kind)); err != nil {
			t.Fatal(err)
		}
		entry[16] = byte(i + 1)
		first := uint64(8 + i*16)
		binary.LittleEndian.PutUint64(entry[32:], first)
		binary.LittleEndian.PutUint64(entry[40:], first+15)
		disk[first*uint64(sector)] = byte(i + 1)
	}

	for _, placement := range [][3]uint64{{1, 127, 2}, {127, 1, 126}} {
		current, other, start := placement[0], placement[1], placement[2]
		header := disk[current*uint64(sector):]
		copy(header, "EFI PART")
		binary.LittleEndian.PutUint32(header[8:], 0x10000)
		binary.LittleEndian.PutUint32(header[12:], 92)
		binary.LittleEndian.PutUint64(header[24:], current)
		binary.LittleEndian.PutUint64(header[32:], other)
		binary.LittleEndian.PutUint64(header[40:], 3)
		binary.LittleEndian.PutUint64(header[48:], 125)
		header[56] = 1
		binary.LittleEndian.PutUint64(header[72:], start)
		binary.LittleEndian.PutUint32(header[80:], 4)
		binary.LittleEndian.PutUint32(header[84:], 128)
		binary.LittleEndian.PutUint32(header[88:], crc32.ChecksumIEEE(table))
		binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
		copy(disk[start*uint64(sector):], table)
	}

	boot := disk[40*sector:]
	copy(boot[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(boot[11:], uint16(sector))
	boot[72], boot[510], boot[511] = 41, 0x55, 0xaa
	return disk
}
