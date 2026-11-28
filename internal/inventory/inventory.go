package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var ErrUnsupported = errors.New("storage inventory requires Windows")

const CollectionTimeout = 2 * time.Minute

type Provider interface {
	Collect(context.Context) (Inventory, error)
}

type Inventory struct {
	SchemaVersion   int              `json:"schemaVersion"`
	Host            Host             `json:"host"`
	Disks           []Disk           `json:"disks"`
	Partitions      []Partition      `json:"partitions"`
	Volumes         []Volume         `json:"volumes"`
	NetworkAdapters []NetworkAdapter `json:"networkAdapters"`
	WindowsFeatures []WindowsFeature `json:"windowsFeatures"`
	Applications    []Application    `json:"applications"`
	Issues          []Issue          `json:"issues"`
}

type NetworkAdapter struct {
	InterfaceIndex uint32   `json:"interfaceIndex"`
	InterfaceGUID  string   `json:"interfaceGuid,omitempty"`
	ConnectionName string   `json:"connectionName,omitempty"`
	PNPDeviceID    string   `json:"pnpDeviceId,omitempty"`
	Description    string   `json:"description"`
	MACAddress     string   `json:"macAddress"`
	IPEnabled      bool     `json:"ipEnabled"`
	DHCPEnabled    *bool    `json:"dhcpEnabled"`
	Addresses      []string `json:"addresses"`
	Subnets        []string `json:"subnets"`
	Gateways       []string `json:"gateways"`
	DNSServers     []string `json:"dnsServers"`
	DNSSuffix      string   `json:"dnsSuffix"`
}

type WindowsFeature struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Type        string `json:"type"`
}

type Application struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	Publisher       string `json:"publisher"`
	RegistryView    string `json:"registryView"`
	RegistryKey     string `json:"registryKey"`
	SystemComponent bool   `json:"systemComponent"`
}

type Issue struct {
	Section string `json:"section"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Host struct {
	WindowsCaption    string `json:"windowsCaption"`
	WindowsVersion    string `json:"windowsVersion"`
	WindowsBuild      string `json:"windowsBuild"`
	Architecture      string `json:"architecture"`
	MachineType       string `json:"machineType"`
	Manufacturer      string `json:"manufacturer"`
	Model             string `json:"model"`
	HypervisorPresent *bool  `json:"hypervisorPresent"`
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
	IsEFI       bool     `json:"isEfi"`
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
	if result.SchemaVersion != 1 {
		return Inventory{}, fmt.Errorf("unsupported inventory schema version %d", result.SchemaVersion)
	}
	if result.Host.WindowsVersion == "" || result.Host.WindowsBuild == "" {
		return Inventory{}, errors.New("storage inventory is missing Windows version or build")
	}
	switch result.Host.MachineType {
	case "virtual", "physical", "unknown":
	default:
		return Inventory{}, fmt.Errorf("invalid inventory machine type %q", result.Host.MachineType)
	}
	if result.Disks == nil || result.Partitions == nil || result.Volumes == nil ||
		result.NetworkAdapters == nil || result.WindowsFeatures == nil ||
		result.Applications == nil || result.Issues == nil {
		return Inventory{}, errors.New("inventory is missing a collection")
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
