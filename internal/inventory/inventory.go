package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

var ErrUnsupported = errors.New("storage inventory requires Windows")

type Provider interface {
	Collect(context.Context) (Inventory, error)
}

type Inventory struct {
	Disks      []Disk      `json:"disks"`
	Partitions []Partition `json:"partitions"`
	Volumes    []Volume    `json:"volumes"`
}

type Disk struct {
	Number             uint32 `json:"number"`
	UniqueID           string `json:"uniqueId"`
	FriendlyName       string `json:"friendlyName"`
	Size               uint64 `json:"size"`
	LogicalSectorSize  uint32 `json:"logicalSectorSize"`
	PhysicalSectorSize uint32 `json:"physicalSectorSize"`
	PartitionStyle     uint16 `json:"partitionStyle"`
	BusType            uint16 `json:"busType"`
	IsBoot             bool   `json:"isBoot"`
	IsSystem           bool   `json:"isSystem"`
	IsOffline          bool   `json:"isOffline"`
	IsReadOnly         bool   `json:"isReadOnly"`
}

type Partition struct {
	DiskNumber  uint32   `json:"diskNumber"`
	Number      uint32   `json:"number"`
	Offset      uint64   `json:"offset"`
	Size        uint64   `json:"size"`
	GPTType     string   `json:"gptType"`
	MBRType     uint16   `json:"mbrType"`
	AccessPaths []string `json:"accessPaths"`
	VolumeIDs   []string `json:"volumeIds"`
	IsBoot      bool     `json:"isBoot"`
	IsSystem    bool     `json:"isSystem"`
	IsHidden    bool     `json:"isHidden"`
	IsActive    bool     `json:"isActive"`
}

type Volume struct {
	ObjectID      string `json:"objectId"`
	Path          string `json:"path"`
	DriveLetter   string `json:"driveLetter"`
	FileSystem    string `json:"fileSystem"`
	Label         string `json:"label"`
	Size          uint64 `json:"size"`
	SizeRemaining uint64 `json:"sizeRemaining"`
}

func collect(ctx context.Context, run func(context.Context) ([]byte, error)) (Inventory, error) {
	data, err := run(ctx)
	if err != nil {
		return Inventory{}, fmt.Errorf("query storage inventory: %w", err)
	}

	var result Inventory
	if err := json.Unmarshal(data, &result); err != nil {
		return Inventory{}, fmt.Errorf("decode storage inventory: %w", err)
	}
	if result.Disks == nil || result.Partitions == nil || result.Volumes == nil {
		return Inventory{}, errors.New("storage inventory is missing a collection")
	}

	disks := make(map[uint32]struct{}, len(result.Disks))
	for _, disk := range result.Disks {
		disks[disk.Number] = struct{}{}
	}
	volumes := make(map[string]struct{}, len(result.Volumes))
	for _, volume := range result.Volumes {
		volumes[volume.ObjectID] = struct{}{}
	}
	for _, partition := range result.Partitions {
		if _, ok := disks[partition.DiskNumber]; !ok {
			return Inventory{}, fmt.Errorf("partition %d references missing disk %d", partition.Number, partition.DiskNumber)
		}
		for _, id := range partition.VolumeIDs {
			if _, ok := volumes[id]; !ok {
				return Inventory{}, fmt.Errorf("partition %d on disk %d references missing volume %q", partition.Number, partition.DiskNumber, id)
			}
		}
	}
	return result, nil
}
