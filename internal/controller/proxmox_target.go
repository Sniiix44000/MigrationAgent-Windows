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
	return nil
}

type proxmoxTargetReport struct {
	ConnectionID string          `json:"connectionId"`
	ObservedAt   time.Time       `json:"observedAt"`
	VM           *hypervisorVM   `json:"vm,omitempty"`
	Storage      *proxmoxStorage `json:"storage,omitempty"`
	Issues       []string        `json:"issues"`
	Network      *[]proxmoxNIC   `json:"network,omitempty"`
	NetworkIssue string          `json:"networkIssue,omitempty"`
}

type proxmoxNIC struct {
	ID       string `json:"id"`
	Bridge   string `json:"bridge,omitempty"`
	VLAN     string `json:"vlan,omitempty"`
	LinkDown bool   `json:"linkDown"`
}

var proxmoxNICKey = regexp.MustCompile(`^net[0-9]+$`)

func readProxmoxNICs(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, target ProxmoxTarget) ([]proxmoxNIC, error) {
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
	interfaces := make([]proxmoxNIC, 0)
	for id, raw := range response.Data {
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

func (e *Engine) inspectTarget(ctx context.Context, migration Migration, includeNetwork bool) (proxmoxTargetReport, error) {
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
	if err != nil || !includeNetwork || report.VM == nil || report.VM.Node != target.Node {
		return report, err
	}
	interfaces, err := readProxmoxNICs(ctx, hypervisorClient, connection.Endpoint, credentials, target)
	if err != nil {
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
