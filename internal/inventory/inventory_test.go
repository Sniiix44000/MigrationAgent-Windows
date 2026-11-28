package inventory

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const inventoryHeader = `"schemaVersion":1,"host":{"windowsVersion":"10.0.20348","windowsBuild":"20348","machineType":"virtual"}`

func TestCollectStorageTopology(t *testing.T) {
	const data = `{` + inventoryHeader + `,
		"disks":[{"number":3,"size":9007199254740993,"logicalSectorSize":512,"physicalSectorSize":4096,"partitionStyle":2}],
		"partitions":[
			{"diskNumber":3,"number":1,"offset":1048576,"size":104857600,"isSystem":true,"accessPaths":[],"volumeIds":[]},
			{"diskNumber":3,"number":2,"offset":106954752,"size":204800,"accessPaths":["C:\\Données\\"],"volumeIds":["volume-1"]}
		],
		"volumes":[{"objectId":"volume-1","driveLetter":"","fileSystem":"NTFS","label":"Données"},{"objectId":"standalone"}],
		"networkAdapters":[{"interfaceIndex":3,"interfaceGuid":"{c498bc6e-233f-4718-9985-2ab23fe52b92}","connectionName":"Ethernet","pnpDeviceId":"ROOT\\NET\\0000","macAddress":"02:00:00:00:00:20","addresses":["192.0.2.3"],"gateways":["192.0.2.1"]}],
		"windowsFeatures":[{"name":"Web-Server","type":"Role"}],
		"applications":[{"name":"Example","version":"1.0","registryView":"Registry64"}],
		"issues":[]
	}`
	result, err := collect(t.Context(), func(context.Context) ([]byte, error) {
		return []byte(data), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SchemaVersion != 1 || result.Host.WindowsBuild != "20348" || result.Host.MachineType != "virtual" {
		t.Fatalf("unexpected host: %+v", result.Host)
	}
	if len(result.Disks) != 1 || result.Disks[0].Size != 9007199254740993 ||
		result.Disks[0].PhysicalSectorSize != 4096 {
		t.Fatalf("unexpected disks: %+v", result.Disks)
	}
	if len(result.Partitions) != 2 || len(result.Partitions[0].VolumeIDs) != 0 ||
		len(result.Partitions[1].VolumeIDs) != 1 || result.Partitions[1].VolumeIDs[0] != "volume-1" ||
		len(result.Partitions[1].AccessPaths) != 1 || result.Partitions[1].AccessPaths[0] != "C:\\Données\\" {
		t.Fatalf("unexpected partitions: %+v", result.Partitions)
	}
	if len(result.Volumes) != 2 || result.Volumes[0].Label != "Données" ||
		result.Volumes[0].DriveLetter != "" || result.Volumes[1].ObjectID != "standalone" {
		t.Fatalf("unexpected volumes: %+v", result.Volumes)
	}
	if len(result.NetworkAdapters) != 1 || len(result.NetworkAdapters[0].Addresses) != 1 ||
		result.NetworkAdapters[0].Addresses[0] != "192.0.2.3" ||
		result.NetworkAdapters[0].InterfaceGUID != "{c498bc6e-233f-4718-9985-2ab23fe52b92}" ||
		result.NetworkAdapters[0].ConnectionName != "Ethernet" ||
		result.NetworkAdapters[0].PNPDeviceID != `ROOT\NET\0000` ||
		result.NetworkAdapters[0].MACAddress != "02:00:00:00:00:20" ||
		len(result.WindowsFeatures) != 1 || result.WindowsFeatures[0].Name != "Web-Server" ||
		len(result.Applications) != 1 || result.Applications[0].RegistryView != "Registry64" {
		t.Fatalf("unexpected extended inventory: %+v", result)
	}
}

const emptyExtendedCollections = `,"networkAdapters":[],"windowsFeatures":[],"applications":[],"issues":[]`

func TestCollectEmptyInventory(t *testing.T) {
	result, err := collect(t.Context(), func(context.Context) ([]byte, error) {
		return []byte(`{` + inventoryHeader + `,"disks":[],"partitions":[],"volumes":[]` + emptyExtendedCollections + `}`), nil
	})
	if err != nil || result.Disks == nil || result.Partitions == nil || result.Volumes == nil {
		t.Fatalf("empty inventory = %+v, %v", result, err)
	}
}

func TestCollectRejectsInvalidInventory(t *testing.T) {
	cases := []struct {
		name    string
		data    string
		message string
	}{
		{"malformed", "{", "decode storage inventory"},
		{"unsupported schema", `{"schemaVersion":2}`, "unsupported inventory schema version 2"},
		{"missing host version", `{"schemaVersion":1,"host":{"machineType":"unknown"}}`, "missing Windows version or build"},
		{"missing collection", `{` + inventoryHeader + `,"disks":[],"partitions":[]}`, "missing a collection"},
		{"unknown disk", `{` + inventoryHeader + `,"disks":[],"partitions":[{"diskNumber":3}],"volumes":[]` + emptyExtendedCollections + `}`, "missing disk 3"},
		{"unknown volume", `{` + inventoryHeader + `,"disks":[{"number":3}],"partitions":[{"diskNumber":3,"volumeIds":["gone"]}],"volumes":[]` + emptyExtendedCollections + `}`, "missing volume"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := collect(t.Context(), func(context.Context) ([]byte, error) {
				return []byte(tc.data), nil
			})
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected %q, got %v", tc.message, err)
			}
		})
	}
}

func TestCollectPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := collect(ctx, func(ctx context.Context) ([]byte, error) {
		return nil, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
