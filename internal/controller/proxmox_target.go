package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type targetCheckFailure struct{ reason string }

func (failure targetCheckFailure) Error() string { return failure.reason }

func (e *Engine) checkLinkedTarget(ctx context.Context, op Operation) error {
	if e.simulation || op.Migration.ProxmoxTarget == nil || (op.Phase != "preflight" && op.Phase != "check_cutover") {
		return nil
	}
	report, err := e.inspectTarget(ctx, op.Migration, false)
	if err != nil {
		return targetCheckFailure{"Impossible de vérifier la cible Proxmox. Vérifiez la connexion et les droits du jeton."}
	}
	if len(report.Issues) > 0 {
		return targetCheckFailure{strings.Join(report.Issues, " ")}
	}
	if report.DiskIssue != "" {
		return targetCheckFailure{report.DiskIssue}
	}
	return nil
}

type proxmoxTargetReport struct {
	TargetName   string            `json:"targetName,omitempty"`
	ConnectionID string            `json:"connectionId"`
	ObservedAt   time.Time         `json:"observedAt"`
	VM           *hypervisorVM     `json:"vm,omitempty"`
	Storage      *proxmoxStorage   `json:"storage,omitempty"`
	Issues       []string          `json:"issues"`
	Network      *[]proxmoxNIC     `json:"network,omitempty"`
	NetworkIssue string            `json:"networkIssue,omitempty"`
	Disks        *[]proxmoxDisk    `json:"disks,omitempty"`
	DiskSizes    map[string]uint64 `json:"diskSizes,omitempty"`
	SelectedDisk proxmoxDisk       `json:"selectedDisk,omitzero"`
	DiskIssue    string            `json:"diskIssue,omitempty"`
}

type proxmoxDisk struct {
	Slot   string `json:"slot"`
	Volume string `json:"volume"`
}

func (disk proxmoxDisk) belongsTo(vmID int, storage string) bool {
	match := proxmoxOwnedVolume.FindStringSubmatch(disk.Volume)
	return proxmoxDiskSlot.MatchString(disk.Slot) && match != nil &&
		match[1] == strconv.Itoa(vmID) && strings.HasPrefix(disk.Volume, storage+":")
}

type proxmoxNIC struct {
	ID       string `json:"id"`
	Bridge   string `json:"bridge,omitempty"`
	VLAN     string `json:"vlan,omitempty"`
	LinkDown bool   `json:"linkDown"`
}

var proxmoxNICKey = regexp.MustCompile(`^net[0-9]+$`)
var proxmoxDiskSlot = regexp.MustCompile(`^(sata|scsi|virtio)[0-9]+$`)
var proxmoxOwnedVolume = regexp.MustCompile(`^[A-Za-z0-9_.-]+:vm-([0-9]+)-disk-[0-9]+$`)

// Proxmox reports configured sizes in binary units. Missing or invalid sizes
// remain unknown; the physical device is checked by the site adapter.
func proxmoxConfiguredSize(raw json.RawMessage) (uint64, bool) {
	var setting string
	if json.Unmarshal(raw, &setting) != nil {
		return 0, false
	}
	fields := strings.Split(setting, ",")
	var size string
	var found bool
	for _, field := range fields[1:] {
		key, value, ok := strings.Cut(field, "=")
		if ok && key == "size" {
			if found {
				return 0, false
			}
			found = true
			size = value
		}
	}
	if size == "" {
		return 0, false
	}
	var multiplier uint64 = 1
	switch size[len(size)-1] {
	case 'K':
		multiplier = 1 << 10
	case 'M':
		multiplier = 1 << 20
	case 'G':
		multiplier = 1 << 30
	case 'T':
		multiplier = 1 << 40
	}
	if multiplier != 1 {
		size = size[:len(size)-1]
	}
	for _, c := range size {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(size, 10, 64)
	if err != nil || n == 0 || n > ^uint64(0)/multiplier {
		return 0, false
	}
	return n * multiplier, true
}

func readProxmoxVMConfig(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, target ProxmoxTarget) (map[string]json.RawMessage, error) {
	var response struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	path := "/api2/json/nodes/" + target.Node + "/qemu/" + strconv.Itoa(target.VMID) + "/config?current=1"
	status, err := hypervisorRequest(ctx, client, http.MethodGet, endpoint+path, proxmoxTokenAuth(credentials), &response)
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if response.Data == nil {
		return nil, problem{"configuration de VM absente de la réponse Proxmox"}
	}
	return response.Data, nil
}

func parseProxmoxNICs(config map[string]json.RawMessage) ([]proxmoxNIC, error) {
	interfaces := make([]proxmoxNIC, 0)
	for id, raw := range config {
		if !proxmoxNICKey.MatchString(id) {
			continue
		}
		var config string
		if err := json.Unmarshal(raw, &config); err != nil || config == "" {
			return nil, problem{"configuration réseau de VM illisible"}
		}
		nic := proxmoxNIC{ID: id}
		for _, field := range strings.Split(config, ",") {
			key, value, _ := strings.Cut(field, "=")
			switch key {
			case "bridge":
				nic.Bridge = value
			case "tag":
				nic.VLAN = value
			case "link_down":
				switch value {
				case "1", "on", "yes", "true":
					nic.LinkDown = true
				case "0", "off", "no", "false":
				default:
					return nil, problem{"état du lien réseau de la VM illisible"}
				}
			}
		}
		interfaces = append(interfaces, nic)
	}
	slices.SortFunc(interfaces, func(a, b proxmoxNIC) int {
		return strings.Compare(a.ID, b.ID)
	})
	return interfaces, nil
}

func proxmoxAdapterDisks(config map[string]json.RawMessage, vmID int, storage string) []proxmoxDisk {
	disks := make([]proxmoxDisk, 0)
	for slot, raw := range config {
		if !proxmoxDiskSlot.MatchString(slot) {
			continue
		}
		var setting string
		if json.Unmarshal(raw, &setting) != nil {
			continue
		}
		volume, options, _ := strings.Cut(setting, ",")
		disk := proxmoxDisk{Slot: slot, Volume: volume}
		if disk.belongsTo(vmID, storage) &&
			!slices.Contains(strings.Split(options, ","), "media=cdrom") {
			disks = append(disks, disk)
		}
	}
	slices.SortFunc(disks, func(a, b proxmoxDisk) int { return strings.Compare(a.Slot, b.Slot) })
	return disks
}

func (e *Engine) inspectTarget(ctx context.Context, migration Migration, includeConfig bool) (proxmoxTargetReport, error) {
	if migration.ProxmoxTarget == nil {
		return proxmoxTargetReport{}, errMissing
	}
	connection, credentials, err := e.hypervisorAccess(ctx, migration.ProxmoxTarget.ConnectionID)
	if err != nil {
		return proxmoxTargetReport{}, err
	}
	if connection.Platform != "proxmox" {
		return proxmoxTargetReport{}, problem{"la connexion enregistrée ne correspond pas à Proxmox"}
	}
	target := *migration.ProxmoxTarget
	report, err := inspectProxmoxTarget(ctx, hypervisorClient, connection.Endpoint, credentials, target, migration.Storage)
	report.TargetName = migration.Target
	report.SelectedDisk = target.Disk
	hasDisk := target.Disk != (proxmoxDisk{})
	if err != nil || (!includeConfig && !hasDisk) || report.VM == nil || report.VM.Node != target.Node || (!includeConfig && report.Storage == nil) {
		return report, err
	}
	config, err := readProxmoxVMConfig(ctx, hypervisorClient, connection.Endpoint, credentials, target)
	if err != nil {
		report.DiskIssue = "Impossible de lire les disques configurés. Vérifiez l’accès du jeton à la configuration de la VM."
	} else {
		disks := proxmoxAdapterDisks(config, target.VMID, migration.Storage)
		report.Disks = &disks
		report.DiskSizes = make(map[string]uint64)
		for _, disk := range disks {
			if size, ok := proxmoxConfiguredSize(config[disk.Slot]); ok {
				report.DiskSizes[disk.Slot] = size
			}
		}
		if hasDisk && !slices.Contains(disks, target.Disk) {
			report.DiskIssue = "Le disque système enregistré n’est plus rattaché à son emplacement sur le stockage cible."
		}
	}
	if !includeConfig {
		return report, nil
	}
	interfaces, err := parseProxmoxNICs(config)
	if config == nil || err != nil {
		report.NetworkIssue = "Impossible de lire la configuration réseau. Vérifiez l’accès du jeton à la configuration de la VM."
	} else {
		report.Network = &interfaces
	}
	return report, nil
}

func inspectProxmoxTarget(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, target ProxmoxTarget, storage string) (proxmoxTargetReport, error) {
	report := proxmoxTargetReport{ConnectionID: target.ConnectionID, ObservedAt: time.Now().UTC(), Issues: []string{}}
	vms, err := readProxmoxVMs(ctx, client, endpoint, credentials)
	if err != nil {
		return report, err
	}
	vmID := strconv.Itoa(target.VMID)
	i := slices.IndexFunc(vms, func(vm hypervisorVM) bool { return vm.ID == vmID })
	if i < 0 {
		report.Issues = append(report.Issues, "La VM n’est plus visible avec cette connexion.")
		return report, nil
	}
	report.VM = &vms[i]
	if report.VM.Node != target.Node {
		report.Issues = append(report.Issues, "La VM n’est plus sur le nœud enregistré.")
		return report, nil
	}
	if report.VM.Status != "stopped" {
		report.Issues = append(report.Issues, "Proxmox ne confirme pas que la VM est arrêtée.")
	}
	storages, err := readProxmoxStorages(ctx, client, endpoint, credentials, report.VM.Node)
	if err != nil {
		return report, err
	}
	i = slices.IndexFunc(storages, func(item proxmoxStorage) bool { return item.ID == storage })
	if i < 0 {
		report.Issues = append(report.Issues, "Le stockage enregistré n’est pas actif ou visible sur le nœud.")
	} else {
		report.Storage = &storages[i]
	}
	return report, nil
}
