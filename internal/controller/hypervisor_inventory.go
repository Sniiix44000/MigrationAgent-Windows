package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type hypervisorVM struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Node   string `json:"node,omitempty"`
	Status string `json:"status"`
}

// Use the controller's system trust store and keep credentials on the configured origin.
var hypervisorClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func isProxmoxTokenID(id string) bool {
	user, token, ok := strings.Cut(id, "!")
	login, realm, hasRealm := strings.Cut(user, "@")
	return ok && hasRealm && login != "" && realm != "" && token != "" &&
		!strings.ContainsAny(id, " \t\r\n=") && !strings.ContainsAny(token, "!@") && !strings.Contains(realm, "@")
}

func hypervisorRequest(ctx context.Context, client *http.Client, method, endpoint string, auth func(*http.Request), result any) (int, error) {
	return hypervisorRequestBody(ctx, client, method, endpoint, nil, auth, result)
}

func hypervisorRequestBody(ctx context.Context, client *http.Client, method, endpoint string, body io.Reader, auth func(*http.Request), result any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	auth(req)
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 || result == nil {
		return res.StatusCode, nil
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if err != nil || len(payload) > 8<<20 {
		return res.StatusCode, problem{"réponse d’inventaire trop volumineuse ou illisible"}
	}
	return res.StatusCode, json.Unmarshal(payload, result)
}

func hypervisorResponse(status int, err error) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return problem{"accès à l’API refusé par l’hyperviseur"}
	case status == 0:
		return problem{"API de l’hyperviseur inaccessible, vérifiez l’adresse et le certificat HTTPS"}
	case err != nil:
		return problem{"réponse API de l’hyperviseur invalide"}
	case status < 200 || status >= 300:
		return problem{fmt.Sprintf("l’API de l’hyperviseur a répondu avec le code HTTP %d", status)}
	}
	return nil
}

func readProxmoxVMs(ctx context.Context, client *http.Client, endpoint string, credentials Credentials) ([]hypervisorVM, error) {
	if !isProxmoxTokenID(credentials.Username) {
		return nil, problem{"configurez un jeton API Proxmox pour cette connexion"}
	}
	var response struct {
		Data []struct {
			ID     int    `json:"vmid"`
			Type   string `json:"type"`
			Name   string `json:"name"`
			Node   string `json:"node"`
			Status string `json:"status"`
		} `json:"data"`
	}
	status, err := hypervisorRequest(ctx, client, http.MethodGet, endpoint+"/api2/json/cluster/resources?type=vm", proxmoxTokenAuth(credentials), &response)
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if response.Data == nil {
		return nil, problem{"inventaire Proxmox absent de la réponse API"}
	}
	items := make([]hypervisorVM, 0, len(response.Data))
	for _, vm := range response.Data {
		if vm.Type == "qemu" && vm.ID > 0 {
			items = append(items, hypervisorVM{ID: strconv.Itoa(vm.ID), Name: vm.Name, Node: vm.Node, Status: vm.Status})
		}
	}
	return items, nil
}

func readVMwareVMs(ctx context.Context, client *http.Client, endpoint string, credentials Credentials) ([]hypervisorVM, error) {
	login := func(req *http.Request) { req.SetBasicAuth(credentials.Username, credentials.Password) }
	sessionPath, vmPath := "/api/session", "/api/vcenter/vm"
	var session string
	status, err := hypervisorRequest(ctx, client, http.MethodPost, endpoint+sessionPath, login, &session)
	legacy := status == http.StatusNotFound || status == http.StatusMethodNotAllowed
	if legacy {
		sessionPath, vmPath = "/rest/com/vmware/cis/session", "/rest/vcenter/vm"
		var response struct {
			Value string `json:"value"`
		}
		status, err = hypervisorRequest(ctx, client, http.MethodPost, endpoint+sessionPath, login, &response)
		session = response.Value
	}
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if session == "" {
		return nil, problem{"jeton de session vCenter absent de la réponse API"}
	}
	auth := func(req *http.Request) { req.Header.Set("vmware-api-session-id", session) }
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = hypervisorRequest(cleanup, client, http.MethodDelete, endpoint+sessionPath, auth, nil)
	}()
	type vmSummary struct {
		ID     string `json:"vm"`
		Name   string `json:"name"`
		Status string `json:"power_state"`
	}
	var summaries []vmSummary
	if legacy {
		var response struct {
			Value []vmSummary `json:"value"`
		}
		status, err = hypervisorRequest(ctx, client, http.MethodGet, endpoint+vmPath, auth, &response)
		summaries = response.Value
	} else {
		status, err = hypervisorRequest(ctx, client, http.MethodGet, endpoint+vmPath, auth, &summaries)
	}
	if err := hypervisorResponse(status, err); err != nil {
		return nil, err
	}
	if summaries == nil {
		return nil, problem{"inventaire vCenter absent de la réponse API"}
	}
	items := make([]hypervisorVM, 0, len(summaries))
	for _, vm := range summaries {
		items = append(items, hypervisorVM{ID: vm.ID, Name: vm.Name, Status: vm.Status})
	}
	return items, nil
}

func (e *Engine) hypervisorAccess(ctx context.Context, id string) (storedConnection, Credentials, error) {
	var connection storedConnection
	err := e.store.View(ctx, func(s *state) error {
		for _, candidate := range s.Connections {
			if candidate.ID == id {
				connection = candidate
				return nil
			}
		}
		return errMissing
	})
	if err != nil {
		return connection, Credentials{}, err
	}
	if connection.Platform != "proxmox" && connection.Platform != "vmware" {
		return connection, Credentials{}, problem{"accès API indisponible pour cet hyperviseur"}
	}
	if e.profileCipher == nil || len(connection.SealedCredentials) == 0 {
		return connection, Credentials{}, problem{"configurez les identifiants API de cette connexion"}
	}
	plain, err := e.profileCipher.Open(nil, nil, connection.SealedCredentials, []byte("hypervisor:"+id))
	if err != nil {
		return connection, Credentials{}, problem{"identifiants illisibles, vérifiez la clé de chiffrement du contrôleur"}
	}
	defer clear(plain)
	var credentials Credentials
	err = json.Unmarshal(plain, &credentials)
	return connection, credentials, err
}

func (e *Engine) connectionInventory(ctx context.Context, id string) ([]hypervisorVM, error) {
	connection, credentials, err := e.hypervisorAccess(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	read := readProxmoxVMs
	if connection.Platform == "vmware" {
		read = readVMwareVMs
	}
	items, err := read(ctx, hypervisorClient, connection.Endpoint, credentials)
	slices.SortFunc(items, func(a, b hypervisorVM) int {
		if order := strings.Compare(a.Name, b.Name); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items, err
}
