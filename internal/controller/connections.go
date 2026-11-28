package controller

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

type hypervisorConnection struct {
	ID             string `json:"id,omitempty"`
	Name           string `json:"name"`
	Platform       string `json:"platform"`
	Endpoint       string `json:"endpoint"`
	HasCredentials bool   `json:"hasCredentials,omitempty"`
}

type storedConnection struct {
	hypervisorConnection
	SealedCredentials []byte `json:"sealedCredentials,omitempty"`
}

func (e *Engine) registerConnections(mux *http.ServeMux, accounts map[string]Account, demo bool) {
	adminOnly := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			a, authenticated := authenticate(r, accounts, demo)
			if !authenticated || !a.can("admin") {
				sendError(w, errForbidden)
				return
			}
			handler(w, r)
		}
	}
	e.registerProxmoxCreation(mux, adminOnly, demo)
	mux.HandleFunc("GET /v1/connections", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		items := []hypervisorConnection{}
		err := e.store.View(r.Context(), func(s *state) error {
			for _, connection := range s.Connections {
				items = append(items, connection.hypervisorConnection)
			}
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		slices.SortFunc(items, func(a, b hypervisorConnection) int { return strings.Compare(a.Name, b.Name) })
		respond(w, http.StatusOK, items)
	}))
	mux.HandleFunc("POST /v1/connections", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			hypervisorConnection
			Credentials *Credentials `json:"credentials,omitempty"`
		}
		if !decode(w, r, &input) {
			return
		}
		input.Name = strings.TrimSpace(input.Name)
		endpoint, err := url.Parse(strings.TrimSpace(input.Endpoint))
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
			endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
			sendError(w, problem{"renseigner une adresse HTTPS sans identifiants, chemin ni paramètres"})
			return
		}
		if input.ID != "" || !slices.Contains([]string{"proxmox", "vmware", "hyperv"}, input.Platform) ||
			input.Name == "" || len(input.Name) > 160 || len(endpoint.Host) > 255 {
			sendError(w, problem{"renseigner le nom et le type de connexion"})
			return
		}
		input.ID, input.Endpoint = rand.Text(), "https://"+strings.ToLower(endpoint.Host)
		sealed, err := e.sealConnectionCredentials(input.ID, input.Credentials)
		if err != nil {
			sendError(w, err)
			return
		}
		input.HasCredentials = len(sealed) > 0
		err = e.store.Update(r.Context(), func(s *state) error {
			for _, existing := range s.Connections {
				if strings.EqualFold(existing.Name, input.Name) ||
					(existing.Platform == input.Platform && existing.Endpoint == input.Endpoint) {
					return problem{"cette connexion est déjà enregistrée"}
				}
			}
			s.Connections = append(s.Connections, storedConnection{hypervisorConnection: input.hypervisorConnection, SealedCredentials: sealed})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusCreated, input.hypervisorConnection)
	}))
	mux.HandleFunc("PUT /v1/connections/{id}/credentials", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var credentials Credentials
		if !decode(w, r, &credentials) {
			return
		}
		id := r.PathValue("id")
		sealed, err := e.sealConnectionCredentials(id, &credentials)
		if err == nil {
			err = e.store.Update(r.Context(), func(s *state) error {
				for i := range s.Connections {
					connection := &s.Connections[i]
					if connection.ID == id {
						if connection.Platform == "proxmox" && !isProxmoxTokenID(strings.TrimSpace(credentials.Username)) {
							return problem{"renseignez un identifiant de jeton Proxmox au format utilisateur@domaine!jeton"}
						}
						connection.SealedCredentials = sealed
						connection.HasCredentials = true
						return nil
					}
				}
				return errMissing
			})
		}
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]bool{"hasCredentials": true})
	}))
	mux.HandleFunc("DELETE /v1/connections/{id}/credentials", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		err := e.store.Update(r.Context(), func(s *state) error {
			for i := range s.Connections {
				connection := &s.Connections[i]
				if connection.ID == id {
					connection.SealedCredentials = nil
					connection.HasCredentials = false
					return nil
				}
			}
			return errMissing
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]bool{"hasCredentials": false})
	}))
	mux.HandleFunc("GET /v1/connections/{id}/inventory", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		if demo {
			sendError(w, errForbidden)
			return
		}
		items, err := e.connectionInventory(r.Context(), r.PathValue("id"))
		if err != nil {
			sendError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		respond(w, http.StatusOK, items)
	}))
}

func (e *Engine) sealConnectionCredentials(id string, credentials *Credentials) ([]byte, error) {
	if credentials == nil {
		return nil, nil
	}
	c := *credentials
	c.Username = strings.TrimSpace(c.Username)
	if e.profileCipher == nil || c.Username == "" || c.Password == "" || len(c.Username) > 160 || len(c.Password) > 1024 {
		return nil, problem{"un compte complet et une clé de chiffrement du contrôleur sont requis"}
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	return e.profileCipher.Seal(nil, nil, plain, []byte("hypervisor:"+id)), nil
}
