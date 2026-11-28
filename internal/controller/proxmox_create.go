package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type proxmoxVMInput struct {
	Node    string `json:"node"`
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Cores   int    `json:"cores"`
	Memory  int    `json:"memory"`
	Bridge  string `json:"bridge,omitempty"`
	Storage string `json:"storage,omitempty"`
	DiskGiB int    `json:"diskGiB,omitempty"`
}

var proxmoxName = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
var proxmoxBridgeName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,14}$`)
var proxmoxStorageID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)

func proxmoxTokenAuth(credentials Credentials) func(*http.Request) {
	return func(req *http.Request) {
		req.Header.Set("Authorization", "PVEAPIToken="+credentials.Username+"="+credentials.Password)
	}
}

func readProxmoxNodes(ctx context.Context, client *http.Client, endpoint string, credentials Credentials) ([]string, error) {
	var response struct {
		Data []struct {
			Name   string `json:"node"`
			Status string `json:"status"`
		} `json:"data"`
	}
	status, err := hypervisorRequest(ctx, client, http.MethodGet,
		endpoint+"/api2/json/nodes", proxmoxTokenAuth(credentials), &response)
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if response.Data == nil {
		return nil, problem{"liste des nœuds absente de la réponse Proxmox"}
	}
	nodes := make([]string, 0, len(response.Data))
	for _, node := range response.Data {
		if node.Status == "online" && proxmoxName.MatchString(node.Name) {
			nodes = append(nodes, node.Name)
		}
	}
	slices.Sort(nodes)
	return slices.Compact(nodes), nil
}

type proxmoxStorage struct {
	ID   string `json:"id"`
	Free *int64 `json:"freeBytes,omitempty"`
	Type string `json:"type,omitempty"`
}

func readProxmoxStorages(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, node string) ([]proxmoxStorage, error) {
	if !proxmoxName.MatchString(node) {
		return nil, problem{"nœud Proxmox invalide"}
	}
	var response struct {
		Data []struct {
			ID     string          `json:"storage"`
			Type   string          `json:"type"`
			Active json.RawMessage `json:"active"`
			Free   *int64          `json:"avail"`
		} `json:"data"`
	}
	status, err := hypervisorRequest(ctx, client, http.MethodGet,
		endpoint+"/api2/json/nodes/"+node+"/storage?content=images&enabled=1", proxmoxTokenAuth(credentials), &response)
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if response.Data == nil {
		return nil, problem{"inventaire des stockages absent de la réponse Proxmox"}
	}
	items := make([]proxmoxStorage, 0, len(response.Data))
	for _, storage := range response.Data {
		if storage.ID != "" && (string(storage.Active) == "1" || string(storage.Active) == "true") {
			items = append(items, proxmoxStorage{ID: storage.ID, Free: storage.Free, Type: storage.Type})
		}
	}
	slices.SortFunc(items, func(a, b proxmoxStorage) int { return strings.Compare(a.ID, b.ID) })
	return items, nil
}

func readProxmoxBridges(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, node string) ([]string, error) {
	if !proxmoxName.MatchString(node) {
		return nil, problem{"nœud Proxmox invalide"}
	}
	var response struct {
		Data []struct {
			Name   string          `json:"iface"`
			Active json.RawMessage `json:"active"`
		} `json:"data"`
	}
	status, err := hypervisorRequest(ctx, client, http.MethodGet,
		endpoint+"/api2/json/nodes/"+node+"/network?type=any_bridge", proxmoxTokenAuth(credentials), &response)
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if response.Data == nil {
		return nil, problem{"liste des ponts absente de la réponse Proxmox"}
	}
	bridges := make([]string, 0, len(response.Data))
	for _, bridge := range response.Data {
		if proxmoxBridgeName.MatchString(bridge.Name) && (string(bridge.Active) == "1" || string(bridge.Active) == "true") {
			bridges = append(bridges, bridge.Name)
		}
	}
	slices.Sort(bridges)
	return slices.Compact(bridges), nil
}

func createProxmoxVM(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, vm proxmoxVMInput) (string, error) {
	if !proxmoxName.MatchString(vm.Node) || !proxmoxName.MatchString(vm.Name) ||
		vm.ID < 100 || vm.ID > 999999999 || vm.Cores < 1 || vm.Cores > 128 ||
		vm.Memory < 512 || vm.Memory > 1048576 {
		return "", problem{"renseignez un nœud, un nom, un VMID et des ressources valides"}
	}
	values := url.Values{
		"vmid": {strconv.Itoa(vm.ID)}, "name": {vm.Name}, "cores": {strconv.Itoa(vm.Cores)},
		"memory": {strconv.Itoa(vm.Memory)}, "start": {"0"}, "onboot": {"0"},
	}
	if vm.Storage != "" || vm.DiskGiB != 0 {
		if !proxmoxStorageID.MatchString(vm.Storage) || vm.DiskGiB < 1 || vm.DiskGiB > 65536 {
			return "", problem{"sélectionnez un stockage et indiquez la taille exacte du disque en Gio (1 à 65536)"}
		}
		storages, err := readProxmoxStorages(ctx, client, endpoint, credentials, vm.Node)
		if err != nil {
			return "", err
		}
		index := slices.IndexFunc(storages, func(storage proxmoxStorage) bool {
			return storage.ID == vm.Storage && (storage.Type == "lvm" || storage.Type == "lvmthin")
		})
		if index < 0 {
			return "", problem{"le stockage LVM sélectionné n’est plus actif ou visible sur ce nœud"}
		}
		if free := storages[index].Free; free != nil && *free < int64(vm.DiskGiB)*(1<<30)+(4<<20) {
			return "", problem{"espace insuffisant pour le disque système et le disque EFI"}
		}
		values.Set("bios", "ovmf")
		values.Set("machine", "q35")
		values.Set("sata0", vm.Storage+":"+strconv.Itoa(vm.DiskGiB)+",format=raw")
		values.Set("efidisk0", vm.Storage+":1,format=raw,efitype=4m,pre-enrolled-keys=0")
		values.Set("boot", "order=sata0")
	}
	if vm.Bridge != "" {
		if !proxmoxBridgeName.MatchString(vm.Bridge) {
			return "", problem{"nom du pont Proxmox invalide"}
		}
		bridges, err := readProxmoxBridges(ctx, client, endpoint, credentials, vm.Node)
		if err != nil {
			return "", err
		}
		if !slices.Contains(bridges, vm.Bridge) {
			return "", problem{"le pont sélectionné n’est plus actif ou visible sur ce nœud"}
		}
		values.Set("net0", "virtio,bridge="+vm.Bridge+",link_down=1")
	}
	var response struct {
		Data string `json:"data"`
	}
	status, err := hypervisorRequestBody(ctx, client, http.MethodPost,
		endpoint+"/api2/json/nodes/"+vm.Node+"/qemu", strings.NewReader(values.Encode()),
		proxmoxTokenAuth(credentials), &response)
	if status == 0 || status >= 200 && status < 300 && (err != nil || !strings.HasPrefix(response.Data, "UPID:"+vm.Node+":")) {
		return "", problem{"création non confirmée, vérifiez le VMID sur Proxmox avant de réessayer"}
	}
	return response.Data, hypervisorResponse(status, err)
}

type proxmoxTaskStatus struct {
	Status string `json:"status"`
	Result string `json:"result"`
}

func readProxmoxTaskStatus(ctx context.Context, client *http.Client, endpoint string, credentials Credentials, node, task string) (proxmoxTaskStatus, error) {
	var response struct {
		Data struct {
			Status string `json:"status"`
			Result string `json:"exitstatus"`
		} `json:"data"`
	}
	status, err := hypervisorRequest(ctx, client, http.MethodGet,
		endpoint+"/api2/json/nodes/"+node+"/tasks/"+url.PathEscape(task)+"/status",
		proxmoxTokenAuth(credentials), &response)
	if err := hypervisorResponse(status, err); err != nil {
		return proxmoxTaskStatus{}, err
	}
	switch response.Data.Status {
	case "running":
		return proxmoxTaskStatus{Status: "running"}, nil
	case "stopped":
		if strings.TrimSpace(response.Data.Result) != "" {
			return proxmoxTaskStatus{Status: "stopped", Result: response.Data.Result}, nil
		}
	}
	return proxmoxTaskStatus{}, problem{"le résultat de la tâche Proxmox est indisponible"}
}

func (e *Engine) registerProxmoxCreation(mux *http.ServeMux, adminOnly func(http.HandlerFunc) http.HandlerFunc, demo bool) {
	access := func(w http.ResponseWriter, r *http.Request) (storedConnection, Credentials, bool) {
		if demo || e.simulation {
			sendError(w, errForbidden)
			return storedConnection{}, Credentials{}, false
		}
		connection, credentials, err := e.hypervisorAccess(r.Context(), r.PathValue("id"))
		if err == nil && (connection.Platform != "proxmox" || !isProxmoxTokenID(credentials.Username)) {
			err = problem{"sélectionnez une connexion Proxmox avec un jeton API"}
		}
		if err != nil {
			sendError(w, err)
		}
		return connection, credentials, err == nil
	}
	mux.HandleFunc("GET /v1/connections/{id}/nodes", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		connection, credentials, ok := access(w, r)
		if !ok {
			return
		}
		nodes, err := readProxmoxNodes(r.Context(), hypervisorClient, connection.Endpoint, credentials)
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, nodes)
	}))
	mux.HandleFunc("GET /v1/connections/{id}/nodes/{node}/storages", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		connection, credentials, ok := access(w, r)
		if !ok {
			return
		}
		items, err := readProxmoxStorages(r.Context(), hypervisorClient, connection.Endpoint, credentials, r.PathValue("node"))
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, items)
	}))
	previewVMConfig := func(disks bool) http.HandlerFunc {
		return adminOnly(func(w http.ResponseWriter, r *http.Request) {
			target := ProxmoxTarget{Node: r.PathValue("node")}
			var err error
			target.VMID, err = strconv.Atoi(r.PathValue("vmid"))
			if err != nil || !proxmoxName.MatchString(target.Node) || target.VMID < 100 || target.VMID > 999999999 {
				sendError(w, problem{"référence de cible Proxmox invalide"})
				return
			}
			connection, credentials, ok := access(w, r)
			if !ok {
				return
			}
			storage := r.URL.Query().Get("storage")
			if disks && !proxmoxStorageID.MatchString(storage) {
				sendError(w, problem{"référence de stockage Proxmox invalide"})
				return
			}
			config, err := readProxmoxVMConfig(r.Context(), hypervisorClient, connection.Endpoint, credentials, target)
			if err != nil {
				sendError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			if disks {
				respond(w, http.StatusOK, proxmoxAdapterDisks(config, target.VMID, storage))
				return
			}
			interfaces, err := parseProxmoxNICs(config)
			if err != nil {
				sendError(w, err)
				return
			}
			respond(w, http.StatusOK, interfaces)
		})
	}
	mux.HandleFunc("GET /v1/connections/{id}/nodes/{node}/vms/{vmid}/network", previewVMConfig(false))
	mux.HandleFunc("GET /v1/connections/{id}/nodes/{node}/vms/{vmid}/disks", previewVMConfig(true))
	mux.HandleFunc("GET /v1/connections/{id}/nodes/{node}/bridges", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		connection, credentials, ok := access(w, r)
		if !ok {
			return
		}
		bridges, err := readProxmoxBridges(r.Context(), hypervisorClient, connection.Endpoint, credentials, r.PathValue("node"))
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, bridges)
	}))
	mux.HandleFunc("POST /v1/connections/{id}/vms", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var input proxmoxVMInput
		if !decode(w, r, &input) {
			return
		}
		connection, credentials, ok := access(w, r)
		if !ok {
			return
		}
		task, err := createProxmoxVM(r.Context(), hypervisorClient, connection.Endpoint, credentials, input)
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusAccepted, map[string]string{"task": task})
	}))
	mux.HandleFunc("GET /v1/connections/{id}/nodes/{node}/tasks/{task}", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		node, task := r.PathValue("node"), r.PathValue("task")
		if !proxmoxName.MatchString(node) || len(task) > 512 || !strings.HasPrefix(task, "UPID:"+node+":") {
			sendError(w, problem{"identifiant de tâche Proxmox invalide"})
			return
		}
		connection, credentials, ok := access(w, r)
		if !ok {
			return
		}
		status, err := readProxmoxTaskStatus(r.Context(), hypervisorClient, connection.Endpoint, credentials, node, task)
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, status)
	}))
}
