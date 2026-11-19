package inventory

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCollectStorageTopology(t *testing.T) {
	const data = `{
		"disks":[{"number":3,"size":9007199254740993,"logicalSectorSize":512,"physicalSectorSize":4096,"partitionStyle":2}],
		"partitions":[
			{"diskNumber":3,"number":1,"offset":1048576,"size":104857600,"isSystem":true,"accessPaths":[],"volumeIds":[]},
			{"diskNumber":3,"number":2,"offset":106954752,"size":204800,"accessPaths":["C:\\Données\\"],"volumeIds":["volume-1"]}
		],
		"volumes":[{"objectId":"volume-1","driveLetter":"","fileSystem":"NTFS","label":"Données"},{"objectId":"standalone"}]
	}`
	result, err := collect(t.Context(), func(context.Context) ([]byte, error) {
		return []byte(data), nil
	})
	if err != nil {
		t.Fatal(err)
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
}

func TestCollectEmptyInventory(t *testing.T) {
	result, err := collect(t.Context(), func(context.Context) ([]byte, error) {
		return []byte(`{"disks":[],"partitions":[],"volumes":[]}`), nil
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
		{"missing collection", `{"disks":[],"partitions":[]}`, "missing a collection"},
		{"unknown disk", `{"disks":[],"partitions":[{"diskNumber":3}],"volumes":[]}`, "missing disk 3"},
		{"unknown volume", `{"disks":[{"number":3}],"partitions":[{"diskNumber":3,"volumeIds":["gone"]}],"volumes":[]}`, "missing volume"},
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
