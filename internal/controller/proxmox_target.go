package controller

import (
	"context"
	"net/http"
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
	report, err := e.inspectTarget(ctx, op.Migration)
	if err != nil {
		return targetCheckFailure{"Impossible de vérifier la cible Proxmox. Vérifiez la connexion et les droits du jeton."}
	}
	if len(report.Issues) > 0 {
		return targetCheckFailure{strings.Join(report.Issues, " ")}
	}
	return nil
}

type proxmoxTargetReport struct {
	ObservedAt time.Time       `json:"observedAt"`
	VM         *hypervisorVM   `json:"vm,omitempty"`
	Storage    *proxmoxStorage `json:"storage,omitempty"`
	Issues     []string        `json:"issues"`
}

func (e *Engine) inspectTarget(ctx context.Context, migration Migration) (proxmoxTargetReport, error) {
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
	return inspectProxmoxTarget(ctx, hypervisorClient, connection.Endpoint, credentials, *migration.ProxmoxTarget, migration.Storage)
}

func inspectProxmoxTarget(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, target ProxmoxTarget, storage string) (proxmoxTargetReport, error) {
	report := proxmoxTargetReport{ObservedAt: time.Now().UTC(), Issues: []string{}}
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
