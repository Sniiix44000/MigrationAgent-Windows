package controller

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"
)

func TestConnectionsKeepCredentialsPrivate(t *testing.T) {
	store := new(MemoryStore)
	e := NewEngine(store, Simulator{}, false)
	if err := e.SetWindowsProfileKey([]byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{22}, 32)))); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e, map[string]Account{
		"admin":   {Password: "test-password-admin", Role: "admin"},
		"observe": {Password: "test-password-observe", Role: "observe"},
	}, false)
	const body = `{"name":"Labo","platform":"proxmox","endpoint":"https://pve.example:8006","credentials":{"username":"example-login","password":"example-password"}}`
	request(t, h, "GET", "/v1/connections", "", "", "observe", 403)
	request(t, h, "POST", "/v1/connections", body, "", "observe", 403)
	created := request(t, h, "POST", "/v1/connections", body, "", "admin", 201)
	request(t, h, "POST", "/v1/connections", body, "", "admin", 409)
	listed := request(t, h, "GET", "/v1/connections", "", "", "admin", 200)
	for _, response := range [][]byte{created.Body.Bytes(), listed.Body.Bytes(), store.data} {
		if bytes.Contains(response, []byte("example-login")) || bytes.Contains(response, []byte("example-password")) {
			t.Fatal("credentials appeared in plaintext")
		}
	}
	var saved state
	if err := json.Unmarshal(store.data, &saved); err != nil {
		t.Fatal(err)
	}
	connection := saved.Connections[0]
	plain, err := e.profileCipher.Open(nil, nil, connection.SealedCredentials, []byte("hypervisor:"+connection.ID))
	if err != nil || !bytes.Contains(plain, []byte("example-login")) || !connection.HasCredentials ||
		bytes.Contains(listed.Body.Bytes(), []byte("sealedCredentials")) {
		t.Fatal("credentials were not stored and reported as expected")
	}
}
