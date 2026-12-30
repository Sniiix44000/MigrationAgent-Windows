// Package ntfs reads NTFS metadata from offline disk images without mounting
// them or writing to them. It indexes the master file table (MFT) records,
// resolves extension records through $ATTRIBUTE_LIST, and projects allocated
// runs to whole-disk candidate blocks for laboratory comparison only.
package ntfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"unicode/utf16"
)

const (
	BlockSize = 1 << 20

	attrAttributeList = 0x20
	attrData          = 0x80
	attrVolumeInfo    = 0x70
	attrEnd           = 0xffffffff

	attrFlagCompressed = 0x0001
	attrFlagEncrypted  = 0x4000
	attrFlagSparse     = 0x8000

	recordFlagInUse   = 0x0001
	recordFlagDir     = 0x0002
	recordHeaderSize  = 48
	maxMFTRecords     = 16 << 20
	maxAttributeBytes = 16 << 20
)

type Image interface {
	io.ReaderAt
	Size() int64
}

type Partition struct {
	Number int
	Offset int64
	Size   int64
}

type Geometry struct {
	BytesPerSector    uint32 `json:"bytesPerSector"`
	SectorsPerCluster uint32 `json:"sectorsPerCluster"`
	ClusterSize       int64  `json:"clusterSize"`
	ClusterCount      int64  `json:"clusterCount"`
	RecordSize        int64  `json:"recordSize"`
	Serial            string `json:"serial"`
	MFTLCN            int64  `json:"mftLcn"`
	MFTMirrLCN        int64  `json:"mftMirrLcn"`
	MajorVersion      int    `json:"majorVersion"`
	MinorVersion      int    `json:"minorVersion"`
}

type Run struct {
	VCN      int64 `json:"vcn"`
	LCN      int64 `json:"lcn,omitempty"`
	Clusters int64 `json:"clusters"`
	Sparse   bool  `json:"sparse,omitempty"`
}

type DiskRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

type Attribute struct {
	Type            uint32      `json:"type"`
	Name            string      `json:"name,omitempty"`
	ID              uint16      `json:"id"`
	Flags           uint16      `json:"flags"`
	NonResident     bool        `json:"nonResident"`
	CompressionUnit uint16      `json:"compressionUnit,omitempty"`
	ResidentSize    uint32      `json:"residentSize,omitempty"`
	ResidentSHA256  string      `json:"residentSha256,omitempty"`
	AllocatedSize   int64       `json:"allocatedSize,omitempty"`
	RealSize        int64       `json:"realSize,omitempty"`
	InitializedSize int64       `json:"initializedSize,omitempty"`
	StartVCN        int64       `json:"startVcn,omitempty"`
	LastVCN         int64       `json:"lastVcn,omitempty"`
	Runs            []Run       `json:"runs,omitempty"`
	DiskRanges      []DiskRange `json:"diskRanges,omitempty"`

	resident []byte
}

type Entry struct {
	RecordNumber     uint64      `json:"recordNumber"`
	Sequence         uint16      `json:"sequence"`
	HardLinks        uint16      `json:"hardLinks"`
	Directory        bool        `json:"directory"`
	ExtensionRecords []uint64    `json:"extensionRecords,omitempty"`
	Attributes       []Attribute `json:"attributes"`
}

type Volume struct {
	PartitionNumber int      `json:"partitionNumber"`
	PartitionOffset int64    `json:"partitionOffset"`
	PartitionSize   int64    `json:"partitionSize"`
	Geometry        Geometry `json:"geometry"`
	RecordCount     uint64   `json:"recordCount"`
	Entries         []*Entry `json:"entries"`

	partitionOffset int64
	partitionSize   int64
	diskSize        int64
	clusterSize     int64
	clusterCount    int64
	recordSize      int64
	recordCount     uint64
	mftRuns         []Run
	mftDataSize     int64
	entriesByNumber map[uint64]*Entry
	recordHashes    map[uint64][32]byte
}

type parsedRecord struct {
	number    uint64
	sequence  uint16
	hardLinks uint16
	directory bool
	inUse     bool
	baseRef   uint64
	attrs     []Attribute
	hash      [32]byte
}

func (p *parsedRecord) extensionBase() (uint64, uint16) {
	return p.baseRef & 0x0000ffffffffffff, uint16(p.baseRef >> 48)
}

// IndexVolume reads the NTFS boot sector and every initialized MFT record from
// an offline image. It returns an error for any structure it cannot interpret
// so the caller can require a full scan instead of publishing candidates.
func IndexVolume(ctx context.Context, disk Image, partition Partition) (*Volume, error) {
	if disk == nil || disk.Size() <= 0 {
		return nil, errors.New("disk image is empty")
	}
	if partition.Number <= 0 || partition.Offset < 0 || partition.Size <= 0 ||
		partition.Offset > disk.Size() || partition.Size > disk.Size()-partition.Offset {
		return nil, errors.New("NTFS partition bounds are outside the disk image")
	}
	volume := &Volume{
		PartitionNumber: partition.Number,
		PartitionOffset: partition.Offset,
		PartitionSize:   partition.Size,
		partitionOffset: partition.Offset,
		partitionSize:   partition.Size,
		diskSize:        disk.Size(),
		entriesByNumber: make(map[uint64]*Entry),
		recordHashes:    make(map[uint64][32]byte),
	}
	if err := volume.readBoot(ctx, disk); err != nil {
		return nil, err
	}
	first, err := indexFirstMFTRecord(ctx, disk, volume)
	if err != nil {
		return nil, err
	}
	mftData, err := findMFTData(first, volume.clusterSize)
	if err != nil {
		return nil, err
	}
	volume.mftRuns = mftData.Runs
	volume.mftDataSize = mftData.InitializedSize
	if volume.mftDataSize <= 0 || volume.mftDataSize%volume.recordSize != 0 {
		return nil, fmt.Errorf("invalid initialized $MFT size %d for record size %d", volume.mftDataSize, volume.recordSize)
	}
	count := uint64(volume.mftDataSize / volume.recordSize)
	if count == 0 || count > maxMFTRecords {
		return nil, fmt.Errorf("unsupported $MFT record count %d", count)
	}
	volume.recordCount = count

	records := make(map[uint64]*parsedRecord, min(count, uint64(maxMFTRecords)))
	data := make([]byte, volume.recordSize)
	for number := uint64(0); number < count; number++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := readStreamAt(disk, volume.mftRuns, volume, int64(number)*volume.recordSize, data); err != nil {
			return nil, fmt.Errorf("read MFT record %d: %w", number, err)
		}
		hash := sha256.Sum256(data)
		volume.recordHashes[number] = hash
		if allZero(data) {
			continue
		}
		if len(data) < 4 || string(data[:4]) != "FILE" {
			if len(data) >= 4 && string(data[:4]) == "BAAD" {
				return nil, fmt.Errorf("MFT record %d is marked BAAD", number)
			}
			return nil, fmt.Errorf("MFT record %d has an invalid signature", number)
		}
		record, err := parseRecord(data, number, volume.Geometry.BytesPerSector, volume.clusterCount)
		if err != nil {
			return nil, fmt.Errorf("MFT record %d: %w", number, err)
		}
		record.hash = hash
		records[number] = record
	}
	if len(records) == 0 || records[0] == nil {
		return nil, errors.New("$MFT record 0 is missing")
	}
	if err := validateVolumeVersion(records); err != nil {
		return nil, err
	}
	if err := volume.buildEntries(records); err != nil {
		return nil, err
	}
	return volume, nil
}

func (volume *Volume) readBoot(ctx context.Context, disk Image) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if volume.PartitionSize < 4096 {
		return errors.New("NTFS partition is too small")
	}
	boot := make([]byte, 4096)
	if _, err := disk.ReadAt(boot[:512], volume.partitionOffset); err != nil {
		return fmt.Errorf("read NTFS boot sector: %w", err)
	}
	if string(boot[3:11]) != "NTFS    " {
		return errors.New("partition does not contain an NTFS boot sector")
	}
	bytesPerSector := uint32(binary.LittleEndian.Uint16(boot[11:13]))
	if bytesPerSector != 512 && bytesPerSector != 1024 && bytesPerSector != 2048 && bytesPerSector != 4096 {
		return fmt.Errorf("unsupported NTFS bytes per sector %d", bytesPerSector)
	}
	if bytesPerSector != 4096 {
		if _, err := disk.ReadAt(boot[:bytesPerSector], volume.partitionOffset); err != nil {
			return fmt.Errorf("read NTFS boot sector: %w", err)
		}
	} else if _, err := disk.ReadAt(boot[:4096], volume.partitionOffset); err != nil {
		return fmt.Errorf("read NTFS boot sector: %w", err)
	}
	if boot[510] != 0x55 || boot[511] != 0xaa {
		return errors.New("invalid NTFS boot sector signature")
	}
	sectorsPerCluster := uint32(boot[13])
	if sectorsPerCluster == 0 || sectorsPerCluster&(sectorsPerCluster-1) != 0 || sectorsPerCluster > 128 {
		return fmt.Errorf("unsupported NTFS sectors per cluster %d", sectorsPerCluster)
	}
	clusterSize := int64(bytesPerSector) * int64(sectorsPerCluster)
	if clusterSize > maxAttributeBytes {
		return fmt.Errorf("unsupported NTFS cluster size %d", clusterSize)
	}
	totalSectors := binary.LittleEndian.Uint64(boot[40:48])
	if totalSectors == 0 || totalSectors > uint64(volume.PartitionSize/int64(bytesPerSector)) {
		return errors.New("NTFS total sectors exceed the partition")
	}
	clusterCount := int64(totalSectors / uint64(sectorsPerCluster))
	if clusterCount <= 0 {
		return errors.New("NTFS volume has no clusters")
	}
	recordSize, err := recordSizeFromByte(boot[64], clusterSize)
	if err != nil {
		return err
	}
	if recordSize < 512 || recordSize > maxAttributeBytes || recordSize%int64(bytesPerSector) != 0 {
		return fmt.Errorf("unsupported NTFS MFT record size %d", recordSize)
	}
	mftLCN := int64(binary.LittleEndian.Uint64(boot[48:56]))
	mftMirrLCN := int64(binary.LittleEndian.Uint64(boot[56:64]))
	if mftLCN < 0 || mftLCN >= clusterCount || mftMirrLCN < 0 || mftMirrLCN >= clusterCount {
		return errors.New("NTFS metadata LCN is outside the volume")
	}
	volume.clusterSize = clusterSize
	volume.clusterCount = clusterCount
	volume.recordSize = recordSize
	volume.Geometry = Geometry{
		BytesPerSector:    bytesPerSector,
		SectorsPerCluster: sectorsPerCluster,
		ClusterSize:       clusterSize,
		ClusterCount:      clusterCount,
		RecordSize:        recordSize,
		Serial:            hex.EncodeToString(boot[72:80]),
		MFTLCN:            mftLCN,
		MFTMirrLCN:        mftMirrLCN,
	}
	return nil
}

func recordSizeFromByte(value byte, clusterSize int64) (int64, error) {
	signed := int8(value)
	if signed > 0 {
		if signed > 127 {
			return 0, errors.New("invalid clusters per MFT record")
		}
		if int64(signed) > maxAttributeBytes/clusterSize {
			return 0, errors.New("MFT record size exceeds limit")
		}
		return int64(signed) * clusterSize, nil
	}
	if signed == 0 || signed < -30 {
		return 0, fmt.Errorf("unsupported clusters per MFT record %d", signed)
	}
	return int64(1) << uint(-signed), nil
}

func indexFirstMFTRecord(ctx context.Context, disk Image, volume *Volume) (*parsedRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	offset := volume.partitionOffset + volume.Geometry.MFTLCN*volume.clusterSize
	if offset < 0 || offset > volume.diskSize || volume.recordSize > volume.diskSize-offset ||
		offset-volume.partitionOffset > volume.partitionSize ||
		volume.recordSize > volume.partitionSize-(offset-volume.partitionOffset) {
		return nil, errors.New("$MFT record 0 is outside the partition")
	}
	data := make([]byte, volume.recordSize)
	if _, err := disk.ReadAt(data, offset); err != nil {
		return nil, fmt.Errorf("read $MFT record 0: %w", err)
	}
	if string(data[:4]) != "FILE" {
		return nil, errors.New("$MFT record 0 has an invalid signature")
	}
	record, err := parseRecord(data, 0, volume.Geometry.BytesPerSector, volume.clusterCount)
	if err != nil {
		return nil, fmt.Errorf("$MFT record 0: %w", err)
	}
	if !record.inUse || record.baseRef != 0 {
		return nil, errors.New("$MFT record 0 is not an in-use base record")
	}
	return record, nil
}

func findMFTData(record *parsedRecord, clusterSize int64) (Attribute, error) {
	var found *Attribute
	for i := range record.attrs {
		attr := &record.attrs[i]
		if attr.Type != attrData || attr.Name != "" {
			continue
		}
		if found != nil {
			return Attribute{}, errors.New("$MFT has multiple unnamed $DATA attributes")
		}
		found = attr
	}
	if found == nil || !found.NonResident {
		return Attribute{}, errors.New("$MFT $DATA is missing or resident")
	}
	if found.StartVCN != 0 || len(found.Runs) == 0 {
		return Attribute{}, errors.New("$MFT $DATA does not start at VCN 0")
	}
	vcn := int64(0)
	for _, run := range found.Runs {
		if run.Sparse {
			return Attribute{}, errors.New("$MFT $DATA contains a sparse run")
		}
		if run.VCN != vcn {
			return Attribute{}, errors.New("$MFT $DATA run list is not contiguous")
		}
		vcn += run.Clusters
	}
	if vcn != found.LastVCN+1 {
		return Attribute{}, errors.New("$MFT $DATA run list does not cover its last VCN")
	}
	if vcn > int64(^uint64(0)>>1)/clusterSize ||
		found.RealSize <= 0 || found.AllocatedSize < found.RealSize ||
		found.InitializedSize < 0 || found.InitializedSize > found.RealSize ||
		found.AllocatedSize > vcn*clusterSize {
		return Attribute{}, errors.New("$MFT $DATA has invalid sizes")
	}
	for _, run := range found.Runs {
		if run.LCN < 0 || run.Clusters <= 0 {
			return Attribute{}, errors.New("$MFT $DATA has an invalid run")
		}
	}
	return *found, nil
}

func validateVolumeVersion(records map[uint64]*parsedRecord) error {
	volume := records[3]
	if volume == nil || !volume.inUse {
		return errors.New("$Volume record 3 is missing")
	}
	var info *Attribute
	for i := range volume.attrs {
		attr := &volume.attrs[i]
		if attr.Type == attrVolumeInfo && attr.Name == "" {
			if info != nil {
				return errors.New("$Volume has multiple $VOLUME_INFORMATION attributes")
			}
			info = attr
		}
	}
	if info == nil || info.NonResident || len(info.resident) < 12 {
		return errors.New("$Volume $VOLUME_INFORMATION is missing or malformed")
	}
	major, minor := int(info.resident[8]), int(info.resident[9])
	if major != 3 {
		return fmt.Errorf("unsupported NTFS version %d.%d", major, minor)
	}
	return nil
}

func parseRecord(data []byte, expected uint64, bytesPerSector uint32, clusterCount int64) (*parsedRecord, error) {
	recordSize := int64(len(data))
	if recordSize < 512 || recordSize%int64(bytesPerSector) != 0 {
		return nil, errors.New("invalid record size for update sequence")
	}
	usaOffset := int(binary.LittleEndian.Uint16(data[4:6]))
	usaCount := int(binary.LittleEndian.Uint16(data[6:8]))
	// NTFS 3 update sequences use a 512-byte stride even on larger logical sectors.
	const updateSequenceStride = 512
	expectedUSA := int(recordSize/updateSequenceStride) + 1
	firstAttr := int(binary.LittleEndian.Uint16(data[20:22]))
	if usaCount != expectedUSA || usaOffset < recordHeaderSize || usaOffset+usaCount*2 > updateSequenceStride-2 ||
		usaOffset+usaCount*2 > firstAttr || firstAttr < recordHeaderSize || firstAttr >= len(data) ||
		firstAttr%8 != 0 {
		return nil, errors.New("invalid update sequence header")
	}
	bytesInUse := int(binary.LittleEndian.Uint32(data[24:28]))
	bytesAllocated := int(binary.LittleEndian.Uint32(data[28:32]))
	if bytesInUse < firstAttr || bytesInUse > len(data) || bytesAllocated != len(data) {
		return nil, errors.New("invalid record use or allocation size")
	}
	fixed := bytes.Clone(data)
	usn := fixed[usaOffset : usaOffset+2]
	for i := 0; i < usaCount-1; i++ {
		position := (i+1)*updateSequenceStride - 2
		if !bytes.Equal(fixed[position:position+2], usn) {
			return nil, errors.New("update sequence array mismatch")
		}
		copy(fixed[position:position+2], fixed[usaOffset+2+i*2:usaOffset+4+i*2])
	}
	sequence := binary.LittleEndian.Uint16(fixed[16:18])
	hardLinks := binary.LittleEndian.Uint16(fixed[18:20])
	flags := binary.LittleEndian.Uint16(fixed[22:24])
	baseRef := binary.LittleEndian.Uint64(fixed[32:40])
	inUse := flags&recordFlagInUse != 0
	recordNumber := uint64(binary.LittleEndian.Uint32(fixed[44:48]))
	// mkntfs can leave this field zero in initialized, inactive slots.
	if recordNumber != expected && (inUse || recordNumber != 0) {
		return nil, fmt.Errorf("record number %d does not match expected %d", recordNumber, expected)
	}
	attrs := make([]Attribute, 0, 8)
	offset := firstAttr
	for {
		if offset+4 > bytesInUse {
			return nil, errors.New("attribute list is not terminated")
		}
		attrType := binary.LittleEndian.Uint32(fixed[offset : offset+4])
		if attrType == attrEnd {
			break
		}
		if offset+16 > bytesInUse {
			return nil, errors.New("truncated attribute header")
		}
		length := int(binary.LittleEndian.Uint32(fixed[offset+4 : offset+8]))
		if length < 24 || length%8 != 0 || length > bytesInUse-offset || length > maxAttributeBytes {
			return nil, fmt.Errorf("invalid attribute length %d", length)
		}
		attr, err := parseAttribute(fixed[offset:offset+length], attrType, clusterCount)
		if err != nil {
			return nil, err
		}
		attrs = append(attrs, attr)
		offset += length
		if len(attrs) > 65536 {
			return nil, errors.New("too many attributes in MFT record")
		}
	}
	hash := sha256.Sum256(fixed)
	return &parsedRecord{
		number:    expected,
		sequence:  sequence,
		hardLinks: hardLinks,
		directory: flags&recordFlagDir != 0,
		inUse:     inUse,
		baseRef:   baseRef,
		attrs:     attrs,
		hash:      hash,
	}, nil
}

func parseAttribute(data []byte, attrType uint32, clusterCount int64) (Attribute, error) {
	nonResident := data[8] != 0
	nameLen := int(data[9])
	nameOffset := int(binary.LittleEndian.Uint16(data[10:12]))
	flags := binary.LittleEndian.Uint16(data[12:14])
	attrID := binary.LittleEndian.Uint16(data[14:16])
	var headerSize int
	if nonResident {
		headerSize = 64
		if flags&(attrFlagCompressed|attrFlagSparse) != 0 {
			headerSize = 72
		}
	} else {
		headerSize = 24
	}
	if len(data) < headerSize ||
		(nameLen > 0 && (nameOffset < headerSize || nameOffset+nameLen*2 > len(data))) {
		return Attribute{}, errors.New("invalid attribute name bounds")
	}
	name := ""
	if nameLen > 0 {
		units := make([]uint16, nameLen)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(data[nameOffset+2*i : nameOffset+2*i+2])
		}
		name = string(utf16.Decode(units))
	}
	attr := Attribute{
		Type:        attrType,
		Name:        name,
		ID:          attrID,
		Flags:       flags,
		NonResident: nonResident,
	}
	if nonResident {
		if flags&attrFlagEncrypted != 0 {
			return Attribute{}, errors.New("encrypted attribute requires fallback")
		}
		startVCN := int64(binary.LittleEndian.Uint64(data[16:24]))
		lastVCN := int64(binary.LittleEndian.Uint64(data[24:32]))
		runlistOffset := int(binary.LittleEndian.Uint16(data[32:34]))
		compressionUnit := binary.LittleEndian.Uint16(data[34:36])
		allocated := int64(binary.LittleEndian.Uint64(data[40:48]))
		real := int64(binary.LittleEndian.Uint64(data[48:56]))
		initialized := int64(binary.LittleEndian.Uint64(data[56:64]))
		// An empty non-resident stream has no VCNs and a terminator-only runlist.
		if startVCN == 0 && lastVCN == -1 && allocated == 0 && real == 0 && initialized == 0 &&
			runlistOffset >= headerSize && runlistOffset < len(data) && data[runlistOffset] == 0 {
			attr.LastVCN = -1
			return attr, nil
		}
		if startVCN < 0 || lastVCN < startVCN || runlistOffset < headerSize || runlistOffset >= len(data) ||
			allocated < 0 || real < 0 || initialized < 0 || initialized > real || real > allocated {
			return Attribute{}, errors.New("invalid non-resident attribute geometry")
		}
		runs, err := decodeRuns(data[runlistOffset:], startVCN, lastVCN, clusterCount)
		if err != nil {
			return Attribute{}, err
		}
		attr.CompressionUnit = compressionUnit
		attr.AllocatedSize = allocated
		attr.RealSize = real
		attr.InitializedSize = initialized
		attr.StartVCN = startVCN
		attr.LastVCN = lastVCN
		attr.Runs = runs
		return attr, nil
	}
	valueLen := int(binary.LittleEndian.Uint32(data[16:20]))
	valueOffset := int(binary.LittleEndian.Uint16(data[20:22]))
	if valueOffset < headerSize || valueOffset > len(data) || valueLen > len(data)-valueOffset {
		return Attribute{}, errors.New("invalid resident attribute value bounds")
	}
	value := data[valueOffset : valueOffset+valueLen]
	sum := sha256.Sum256(value)
	attr.ResidentSize = uint32(valueLen)
	attr.ResidentSHA256 = hex.EncodeToString(sum[:])
	attr.resident = bytes.Clone(value)
	return attr, nil
}

func decodeRuns(data []byte, startVCN, lastVCN, clusterCount int64) ([]Run, error) {
	runs := make([]Run, 0, 4)
	vcn := startVCN
	lcn := int64(0)
	for position := 0; position < len(data); {
		header := data[position]
		position++
		if header == 0 {
			if vcn != lastVCN+1 {
				return nil, errors.New("run list does not cover the declared VCN range")
			}
			return runs, nil
		}
		lengthSize := int(header & 0x0f)
		offsetSize := int(header >> 4)
		if lengthSize == 0 || lengthSize > 8 || offsetSize > 8 || position+lengthSize+offsetSize > len(data) {
			return nil, errors.New("invalid data run header")
		}
		length, err := littleUnsigned(data[position : position+lengthSize])
		if err != nil || length == 0 || length > uint64(clusterCount) {
			return nil, errors.New("invalid data run length")
		}
		position += lengthSize
		run := Run{VCN: vcn, Clusters: int64(length)}
		if offsetSize == 0 {
			run.Sparse = true
		} else {
			delta, err := littleSigned(data[position : position+offsetSize])
			if err != nil {
				return nil, err
			}
			position += offsetSize
			if (delta > 0 && lcn > clusterCount-delta) || delta < -lcn {
				return nil, errors.New("data run LCN overflows the volume")
			}
			lcn += delta
			if lcn < 0 || lcn >= clusterCount || int64(length) > clusterCount-lcn {
				return nil, errors.New("data run exceeds the volume cluster count")
			}
			run.LCN = lcn
		}
		if int64(length) > lastVCN+1-vcn {
			return nil, errors.New("data run exceeds the declared last VCN")
		}
		runs = append(runs, run)
		vcn += int64(length)
	}
	return nil, errors.New("data run list is not terminated")
}

func littleUnsigned(data []byte) (uint64, error) {
	if len(data) < 1 || len(data) > 8 {
		return 0, errors.New("invalid integer width")
	}
	var value uint64
	for i := len(data) - 1; i >= 0; i-- {
		value = value<<8 | uint64(data[i])
	}
	return value, nil
}

func littleSigned(data []byte) (int64, error) {
	if len(data) < 1 || len(data) > 8 {
		return 0, errors.New("invalid signed integer width")
	}
	var value int64
	for i := len(data) - 1; i >= 0; i-- {
		value = value<<8 | int64(data[i])
	}
	if data[len(data)-1]&0x80 != 0 && len(data) < 8 {
		value |= -int64(1) << uint(len(data)*8)
	}
	return value, nil
}

func allZero(data []byte) bool {
	for _, value := range data {
		if value != 0 {
			return false
		}
	}
	return true
}

func readStreamAt(disk Image, runs []Run, volume *Volume, offset int64, data []byte) error {
	if offset < 0 || int64(len(data)) > volume.mftDataSize-offset {
		return errors.New("read outside the initialized $MFT stream")
	}
	dataOffset := 0
	position := offset
	for dataOffset < len(data) {
		vcn := position / volume.clusterSize
		var selected *Run
		for i := range runs {
			run := &runs[i]
			if vcn >= run.VCN && vcn < run.VCN+run.Clusters {
				selected = run
				break
			}
		}
		if selected == nil || selected.Sparse {
			return fmt.Errorf("$MFT stream has no allocated run at VCN %d", vcn)
		}
		runStart := selected.VCN * volume.clusterSize
		runEnd := (selected.VCN + selected.Clusters) * volume.clusterSize
		chunkEnd := min(runEnd, position+int64(len(data)-dataOffset))
		length := chunkEnd - position
		diskOffset := volume.partitionOffset + selected.LCN*volume.clusterSize + (position - runStart)
		if diskOffset < volume.partitionOffset || diskOffset > volume.diskSize ||
			length > volume.diskSize-diskOffset || length > volume.partitionSize-(diskOffset-volume.partitionOffset) {
			return errors.New("$MFT run is outside the disk image")
		}
		if _, err := disk.ReadAt(data[dataOffset:dataOffset+int(length)], diskOffset); err != nil {
			return err
		}
		position += length
		dataOffset += int(length)
	}
	return nil
}

func (volume *Volume) buildEntries(records map[uint64]*parsedRecord) error {
	extensions := make(map[uint64][]*parsedRecord)
	for number, record := range records {
		if !record.inUse || record.baseRef == 0 {
			continue
		}
		baseNumber, baseSequence := record.extensionBase()
		base := records[baseNumber]
		if baseNumber == number || base == nil || !base.inUse || base.baseRef != 0 || base.sequence != baseSequence {
			return fmt.Errorf("MFT record %d has an unresolved base reference", number)
		}
		extensions[baseNumber] = append(extensions[baseNumber], record)
	}
	numbers := make([]uint64, 0, len(records))
	for number := range records {
		numbers = append(numbers, number)
	}
	sort.Slice(numbers, func(i, j int) bool { return numbers[i] < numbers[j] })
	for _, number := range numbers {
		record := records[number]
		if !record.inUse || record.baseRef != 0 {
			continue
		}
		ext := extensions[number]
		sort.Slice(ext, func(i, j int) bool { return ext[i].number < ext[j].number })
		if err := validateAttributeList(record, ext, records, number); err != nil {
			return fmt.Errorf("MFT record %d: %w", number, err)
		}
		entry := &Entry{
			RecordNumber: number,
			Sequence:     record.sequence,
			HardLinks:    record.hardLinks,
			Directory:    record.directory,
			Attributes:   append([]Attribute(nil), record.attrs...),
		}
		for _, extension := range ext {
			entry.ExtensionRecords = append(entry.ExtensionRecords, extension.number)
			entry.Attributes = append(entry.Attributes, extension.attrs...)
		}
		if err := volume.attachDiskRanges(entry); err != nil {
			return fmt.Errorf("MFT record %d: %w", number, err)
		}
		volume.Entries = append(volume.Entries, entry)
		volume.entriesByNumber[number] = entry
	}
	return nil
}

func validateAttributeList(base *parsedRecord, extensions []*parsedRecord, records map[uint64]*parsedRecord, baseNumber uint64) error {
	listed := make(map[uint64]bool)
	baseReference := uint64(baseNumber) | uint64(base.sequence)<<48
	for i := range base.attrs {
		attr := &base.attrs[i]
		if attr.Type != attrAttributeList || attr.Name != "" {
			continue
		}
		if attr.NonResident {
			return errors.New("non-resident $ATTRIBUTE_LIST requires fallback")
		}
		value := attr.resident
		for offset := 0; offset < len(value); {
			if len(value)-offset < 24 {
				return errors.New("truncated $ATTRIBUTE_LIST entry")
			}
			entry := value[offset:]
			entryLength := int(binary.LittleEndian.Uint16(entry[4:6]))
			nameLength := int(entry[6])
			nameOffset := int(entry[7])
			if entryLength < 24 || entryLength%8 != 0 || entryLength > len(entry) ||
				nameOffset < 24 || (nameLength > 0 && nameOffset+nameLength*2 > entryLength) {
				return errors.New("invalid $ATTRIBUTE_LIST entry bounds")
			}
			entryType := binary.LittleEndian.Uint32(entry[0:4])
			entryID := binary.LittleEndian.Uint16(entry[24:26])
			name := ""
			if nameLength > 0 {
				units := make([]uint16, nameLength)
				for j := range units {
					units[j] = binary.LittleEndian.Uint16(entry[nameOffset+2*j : nameOffset+2*j+2])
				}
				name = string(utf16.Decode(units))
			}
			ref := binary.LittleEndian.Uint64(entry[16:24])
			targetNumber := ref & 0x0000ffffffffffff
			targetSequence := uint16(ref >> 48)
			target := records[targetNumber]
			if target == nil || !target.inUse || target.sequence != targetSequence {
				return fmt.Errorf("$ATTRIBUTE_LIST references unresolved record %d", targetNumber)
			}
			if targetNumber != baseNumber {
				if target.baseRef != baseReference {
					return fmt.Errorf("$ATTRIBUTE_LIST references record %d from another base", targetNumber)
				}
				listed[targetNumber] = true
			}
			found := false
			for j := range target.attrs {
				candidate := &target.attrs[j]
				if candidate.Type == entryType && candidate.ID == entryID && candidate.Name == name {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("$ATTRIBUTE_LIST references missing attribute in record %d", targetNumber)
			}
			offset += entryLength
		}
	}
	for _, extension := range extensions {
		if !listed[extension.number] {
			return fmt.Errorf("extension record %d is not referenced by $ATTRIBUTE_LIST", extension.number)
		}
	}
	return nil
}

func (volume *Volume) attachDiskRanges(entry *Entry) error {
	for i := range entry.Attributes {
		attr := &entry.Attributes[i]
		attr.DiskRanges = attr.DiskRanges[:0]
		for _, run := range attr.Runs {
			if run.Sparse {
				continue
			}
			offset := volume.partitionOffset + run.LCN*volume.clusterSize
			length := run.Clusters * volume.clusterSize
			if offset < volume.partitionOffset || length <= 0 || length > volume.partitionSize ||
				offset > volume.partitionOffset+volume.partitionSize ||
				length > volume.PartitionSize-(offset-volume.partitionOffset) ||
				offset > volume.diskSize || length > volume.diskSize-offset {
				return errors.New("physical run is outside the partition or disk")
			}
			attr.DiskRanges = append(attr.DiskRanges, DiskRange{Offset: offset, Length: length})
		}
	}
	return nil
}

// ValidateGeometryMatches verifies that two indexed views describe the same
// NTFS volume geometry before their candidates are combined.
func ValidateGeometryMatches(base, current *Volume) error {
	if base.PartitionNumber != current.PartitionNumber || base.PartitionOffset != current.PartitionOffset ||
		base.PartitionSize != current.PartitionSize || base.Geometry.ClusterSize != current.Geometry.ClusterSize ||
		base.Geometry.RecordSize != current.Geometry.RecordSize ||
		base.Geometry.ClusterCount != current.Geometry.ClusterCount ||
		base.Geometry.Serial != current.Geometry.Serial {
		return errors.New("NTFS geometry or volume identity changed between views")
	}
	return nil
}

type DiffSummary struct {
	BaseRecords       uint64 `json:"baseRecords"`
	CurrentRecords    uint64 `json:"currentRecords"`
	ChangedEntries    int    `json:"changedEntries"`
	CreatedEntries    int    `json:"createdEntries"`
	DeletedEntries    int    `json:"deletedEntries"`
	ChangedMFTRecords int    `json:"changedMftRecords"`
	MetadataRanges    int    `json:"metadataRanges"`
}

// CandidateBlocks compares two indexes and returns sorted, unique, 1 MiB
// aligned whole-disk block offsets. It includes old and new runs of every
// changed, created or deleted object, changed MFT record blocks, and the data
// runs of core NTFS metadata files. Sparse runs are never read.
func CandidateBlocks(base, current *Volume, diskSize int64) ([]int64, DiffSummary, error) {
	if base == nil || current == nil {
		return nil, DiffSummary{}, errors.New("missing NTFS volume index")
	}
	if err := ValidateGeometryMatches(base, current); err != nil {
		return nil, DiffSummary{}, err
	}
	if diskSize <= 0 || base.diskSize != diskSize || current.diskSize != diskSize {
		return nil, DiffSummary{}, errors.New("disk image size does not match the indexed volumes")
	}
	summary := DiffSummary{
		BaseRecords:    base.recordCount,
		CurrentRecords: current.recordCount,
	}
	blocks := make(map[int64]struct{})
	// Core metadata files carry allocation, journal and index state that can
	// change without a structural MFT record change. $MFT itself (record 0)
	// is covered record by record instead of unconditionally reading it whole.
	for number := uint64(1); number <= 11; number++ {
		for _, view := range []*Volume{base, current} {
			if entry := view.entriesByNumber[number]; entry != nil {
				summary.MetadataRanges += len(entry.Attributes)
				if err := addEntryBlocks(view, entry, blocks); err != nil {
					return nil, DiffSummary{}, err
				}
			}
		}
	}

	allRecords := make(map[uint64]struct{}, len(base.recordHashes)+len(current.recordHashes))
	for number := range base.recordHashes {
		allRecords[number] = struct{}{}
	}
	for number := range current.recordHashes {
		allRecords[number] = struct{}{}
	}
	for number := range allRecords {
		baseHash, inBase := base.recordHashes[number]
		currentHash, inCurrent := current.recordHashes[number]
		if inBase && inCurrent && baseHash == currentHash {
			continue
		}
		summary.ChangedMFTRecords++
		if inBase {
			if err := addRecordBlocks(base, number, blocks); err != nil {
				return nil, DiffSummary{}, err
			}
		}
		if inCurrent {
			if err := addRecordBlocks(current, number, blocks); err != nil {
				return nil, DiffSummary{}, err
			}
		}
	}

	allEntries := make(map[uint64]struct{}, len(base.entriesByNumber)+len(current.entriesByNumber))
	for number := range base.entriesByNumber {
		allEntries[number] = struct{}{}
	}
	for number := range current.entriesByNumber {
		allEntries[number] = struct{}{}
	}
	for number := range allEntries {
		baseEntry := base.entriesByNumber[number]
		currentEntry := current.entriesByNumber[number]
		if baseEntry != nil && currentEntry != nil && entryFingerprint(baseEntry) == entryFingerprint(currentEntry) {
			continue
		}
		switch {
		case baseEntry == nil:
			summary.CreatedEntries++
		case currentEntry == nil:
			summary.DeletedEntries++
		default:
			summary.ChangedEntries++
		}
		if baseEntry != nil {
			if err := addEntryBlocks(base, baseEntry, blocks); err != nil {
				return nil, DiffSummary{}, err
			}
		}
		if currentEntry != nil {
			if err := addEntryBlocks(current, currentEntry, blocks); err != nil {
				return nil, DiffSummary{}, err
			}
		}
	}
	result := make([]int64, 0, len(blocks))
	for offset := range blocks {
		result = append(result, offset)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, summary, nil
}

func addEntryBlocks(volume *Volume, entry *Entry, blocks map[int64]struct{}) error {
	for i := range entry.Attributes {
		for _, run := range entry.Attributes[i].Runs {
			if run.Sparse {
				continue
			}
			if err := volume.addPhysicalRange(run.LCN*volume.clusterSize, run.Clusters*volume.clusterSize, blocks); err != nil {
				return err
			}
		}
	}
	return nil
}

func addRecordBlocks(volume *Volume, number uint64, blocks map[int64]struct{}) error {
	if number >= volume.recordCount {
		return fmt.Errorf("MFT record %d is outside the indexed record count", number)
	}
	start := int64(number) * volume.recordSize
	end := start + volume.recordSize
	if start < 0 || end > volume.mftDataSize {
		return fmt.Errorf("MFT record %d is outside the initialized $MFT stream", number)
	}
	position := start
	for position < end {
		vcn := position / volume.clusterSize
		var selected *Run
		for i := range volume.mftRuns {
			run := &volume.mftRuns[i]
			if vcn >= run.VCN && vcn < run.VCN+run.Clusters {
				selected = run
				break
			}
		}
		if selected == nil || selected.Sparse {
			return fmt.Errorf("$MFT has no allocated run for record %d", number)
		}
		runStart := selected.VCN * volume.clusterSize
		runEnd := (selected.VCN + selected.Clusters) * volume.clusterSize
		chunkEnd := min(runEnd, end)
		offset := selected.LCN*volume.clusterSize + (position - runStart)
		if err := volume.addPhysicalRange(offset, chunkEnd-position, blocks); err != nil {
			return err
		}
		position = chunkEnd
	}
	return nil
}

func (volume *Volume) addPhysicalRange(offset, length int64, blocks map[int64]struct{}) error {
	if offset < 0 || length <= 0 || offset > volume.partitionSize || length > volume.partitionSize-offset {
		return errors.New("candidate range is outside the NTFS partition")
	}
	diskOffset := volume.partitionOffset + offset
	if diskOffset < 0 || diskOffset > volume.diskSize || length > volume.diskSize-diskOffset {
		return errors.New("candidate range is outside the disk image")
	}
	end := diskOffset + length
	for block := diskOffset - diskOffset%BlockSize; block < end; block += BlockSize {
		if block < 0 || block >= volume.diskSize {
			return errors.New("candidate block is outside the disk image")
		}
		blocks[block] = struct{}{}
	}
	return nil
}

func entryFingerprint(entry *Entry) [32]byte {
	hash := sha256.New()
	var buffer [8]byte
	writeU16 := func(value uint16) {
		binary.LittleEndian.PutUint16(buffer[:2], value)
		hash.Write(buffer[:2])
	}
	writeU32 := func(value uint32) {
		binary.LittleEndian.PutUint32(buffer[:4], value)
		hash.Write(buffer[:4])
	}
	writeI64 := func(value int64) {
		binary.LittleEndian.PutUint64(buffer[:8], uint64(value))
		hash.Write(buffer[:8])
	}
	writeU16(entry.Sequence)
	writeU16(entry.HardLinks)
	if entry.Directory {
		hash.Write([]byte{1})
	} else {
		hash.Write([]byte{0})
	}
	writeU32(uint32(len(entry.Attributes)))
	for i := range entry.Attributes {
		attr := &entry.Attributes[i]
		writeU32(attr.Type)
		writeU16(attr.ID)
		writeU16(attr.Flags)
		writeU16(attr.CompressionUnit)
		hash.Write([]byte(attr.Name))
		hash.Write([]byte{0})
		if attr.NonResident {
			hash.Write([]byte{1})
			writeI64(attr.AllocatedSize)
			writeI64(attr.RealSize)
			writeI64(attr.InitializedSize)
			writeI64(attr.StartVCN)
			writeI64(attr.LastVCN)
			writeI64(int64(len(attr.Runs)))
			for _, run := range attr.Runs {
				writeI64(run.VCN)
				writeI64(run.LCN)
				writeI64(run.Clusters)
				if run.Sparse {
					hash.Write([]byte{1})
				} else {
					hash.Write([]byte{0})
				}
			}
		} else {
			writeI64(0)
			writeU32(attr.ResidentSize)
			hash.Write([]byte(attr.ResidentSHA256))
		}
	}
	var sum [32]byte
	copy(sum[:], hash.Sum(nil))
	return sum
}
