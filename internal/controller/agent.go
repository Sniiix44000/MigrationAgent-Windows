package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"migrationagent-windows/internal/inventory"
)

// AgentEndpoint is local controller configuration, never an address or secret
// supplied by an operator through the Web interface.
type AgentEndpoint struct {
	Origin    string `json:"origin"`
	TokenFile string `json:"tokenFile"`
}

type InventorySummary struct {
	Windows      string            `json:"windows"`
	Architecture string            `json:"architecture"`
	DiskBytes    uint64            `json:"diskBytes"`
	Compatible   bool              `json:"compatible"`
	Reasons      []string          `json:"reasons,omitempty"`
	Details      *inventoryDetails `json:"details,omitempty"`
	ObservedAt   *time.Time        `json:"observedAt,omitempty"`
}

type inventoryDetails struct {
	Host            inventory.Host             `json:"host"`
	Disks           []inventory.Disk           `json:"disks"`
	Partitions      []inventory.Partition      `json:"partitions"`
	Volumes         []inventory.Volume         `json:"volumes"`
	NetworkAdapters []inventory.NetworkAdapter `json:"networkAdapters"`
	Issues          []inventory.Issue          `json:"issues"`
}

// AgentRunner adds the native read-only inventory API to the phase runner.
type AgentRunner struct {
	Fallback Runner
	Sources  map[string]AgentEndpoint
}

func (r AgentRunner) Ready(phase string) bool {
	if phase == "inventory" {
		return len(r.Sources) > 0
	}
	return r.Fallback.Ready(phase)
}

func (r AgentRunner) Run(ctx context.Context, op Operation) (Metrics, error) {
	if op.Phase != "inventory" {
		return r.Fallback.Run(ctx, op)
	}
	source, ok := r.Sources[op.Migration.Source]
	if !ok {
		return Metrics{}, errors.New("no configured source endpoint")
	}
	u, err := url.Parse(source.Origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return Metrics{}, errors.New("invalid agent HTTPS origin")
	}
	tokenFile, err := os.Open(source.TokenFile)
	if err != nil {
		return Metrics{}, err
	}
	token, err := io.ReadAll(io.LimitReader(tokenFile, 4097))
	tokenFile.Close()
	if err != nil || len(token) > 4096 || strings.TrimSpace(string(token)) == "" {
		return Metrics{}, errors.New("invalid agent token")
	}
	u.Path = "/v1/inventory"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Metrics{}, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	client := &http.Client{
		Timeout:       inventory.CollectionTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(req)
	if err != nil {
		return Metrics{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Metrics{}, errors.New("inventory request failed")
	}
	var data inventory.Inventory
	decoder := json.NewDecoder(io.LimitReader(response.Body, 8<<20))
	if err = decoder.Decode(&data); err != nil || decoder.Decode(new(any)) != io.EOF || data.SchemaVersion != 1 {
		return Metrics{}, errors.New("invalid inventory response")
	}
	summary := summarizeInventory(data, time.Now().UTC())
	return Metrics{Inventory: &summary}, nil
}

func summarizeInventory(data inventory.Inventory, observedAt time.Time) InventorySummary {
	out := InventorySummary{
		Windows: data.Host.WindowsCaption, Architecture: data.Host.Architecture,
		ObservedAt: &observedAt,
		Details: &inventoryDetails{
			Host: data.Host, Disks: data.Disks, Partitions: data.Partitions, Volumes: data.Volumes,
			NetworkAdapters: data.NetworkAdapters, Issues: data.Issues,
		},
	}
	if data.Host.WindowsBuild != "26100" || !strings.Contains(strings.ToLower(data.Host.WindowsCaption), "windows server 2025") {
		out.Reasons = append(out.Reasons, "Le pilote cible Windows Server 2025.")
	}
	switch strings.ToLower(data.Host.Architecture) {
	case "64-bit", "x64", "amd64", "64 bits", "64-bit operating system":
	default:
		out.Reasons = append(out.Reasons, "Architecture x64 à vérifier.")
	}
	var boot uint32
	var systemDisk bool
	for _, disk := range data.Disks {
		if !disk.IsBoot {
			continue
		}
		boot, systemDisk, out.DiskBytes = disk.Number, true, disk.Size
		if disk.PartitionStyle != 2 || disk.LogicalSectorSize != 512 || disk.IsOffline || disk.IsReadOnly {
			out.Reasons = append(out.Reasons, "Disque Windows GPT en ligne avec secteurs de 512 octets requis.")
		}
		break
	}
	if !systemDisk {
		out.Reasons = append(out.Reasons, "Disque Windows introuvable.")
	}
	var efi, ntfs bool
	for _, partition := range data.Partitions {
		if systemDisk && partition.DiskNumber == boot && partition.IsEFI {
			efi = true
			break
		}
	}
	for _, volume := range data.Volumes {
		if strings.EqualFold(strings.TrimSuffix(volume.DriveLetter, ":"), "C") && strings.EqualFold(volume.FileSystem, "NTFS") {
			ntfs = true
			break
		}
	}
	if !efi {
		out.Reasons = append(out.Reasons, "Partition EFI introuvable sur le disque Windows.")
	}
	if !ntfs {
		out.Reasons = append(out.Reasons, "Volume C: NTFS introuvable.")
	}
	out.Compatible = len(out.Reasons) == 0
	return out
}
