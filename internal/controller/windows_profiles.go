package controller

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

type windowsProfile struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
}

type storedWindowsProfile struct {
	windowsProfile
	SealedPassword []byte `json:"sealedPassword"`
}

// SetWindowsProfileKey accepts a base64-encoded 256-bit key from outside the database.
func (e *Engine) SetWindowsProfileKey(encoded []byte) error {
	key, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(encoded)))
	if err != nil || len(key) != 32 {
		return errors.New("Windows profile key must contain 32 base64-encoded bytes")
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	e.profileCipher, err = cipher.NewGCMWithRandomNonce(block)
	return err
}

func (e *Engine) profileCredentials(s *state, id string) (*Credentials, error) {
	profile, found := s.WindowsProfiles[id]
	if e.profileCipher == nil || !found {
		return nil, problem{"profil Windows indisponible"}
	}
	password, err := e.profileCipher.Open(nil, nil, profile.SealedPassword, []byte(id))
	if err != nil {
		return nil, problem{"impossible d’ouvrir le secret du profil Windows"}
	}
	defer clear(password)
	return &Credentials{Username: profile.Username, Password: string(password)}, nil
}

func (e *Engine) registerWindowsProfiles(mux *http.ServeMux, accounts map[string]Account, demo bool) {
	if e.profileCipher == nil {
		return
	}
	mux.HandleFunc("GET /v1/windows-profiles", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, demo)
		if !a.can("deploy") {
			sendError(w, errForbidden)
			return
		}
		out := struct {
			Profiles []windowsProfile `json:"profiles"`
			Default  string           `json:"defaultProfileId"`
		}{Profiles: []windowsProfile{}}
		err := e.store.View(r.Context(), func(s *state) error {
			out.Default = s.DefaultWindowsProfile
			for _, profile := range s.WindowsProfiles {
				out.Profiles = append(out.Profiles, profile.windowsProfile)
			}
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		slices.SortFunc(out.Profiles, func(a, b windowsProfile) int {
			if byName := strings.Compare(a.Name, b.Name); byName != 0 {
				return byName
			}
			return strings.Compare(a.ID, b.ID)
		})
		respond(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /v1/windows-profiles", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, demo)
		if !a.can("admin") {
			sendError(w, errForbidden)
			return
		}
		var input struct {
			Name string `json:"name"`
			Credentials
			Default bool `json:"makeDefault"`
		}
		if !decode(w, r, &input) {
			return
		}
		input.Name, input.Username = strings.TrimSpace(input.Name), strings.TrimSpace(input.Username)
		if input.Name == "" || len(input.Name) > 160 || input.Username == "" || len(input.Username) > 160 || input.Password == "" || len(input.Password) > 1024 {
			sendError(w, problem{"nom du profil et identifiants Windows valides requis"})
			return
		}
		id := rand.Text()
		public := windowsProfile{ID: id, Name: input.Name, Username: input.Username}
		sealed := e.profileCipher.Seal(nil, nil, []byte(input.Password), []byte(id))
		err := e.store.Update(r.Context(), func(s *state) error {
			if s.WindowsProfiles == nil {
				s.WindowsProfiles = make(map[string]storedWindowsProfile)
			}
			for _, profile := range s.WindowsProfiles {
				if strings.EqualFold(profile.Name, input.Name) {
					return problem{"un profil Windows porte déjà ce nom"}
				}
			}
			s.WindowsProfiles[id] = storedWindowsProfile{windowsProfile: public, SealedPassword: sealed}
			if input.Default {
				s.DefaultWindowsProfile = id
			}
			s.Audit = append(s.Audit, Event{At: time.Now().UTC(), Actor: a.name, Action: "windows_profile_created", Step: id})
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusCreated, public)
	})
	mux.HandleFunc("PUT /v1/windows-profiles/default", func(w http.ResponseWriter, r *http.Request) {
		a, _ := authenticate(r, accounts, demo)
		if !a.can("admin") {
			sendError(w, errForbidden)
			return
		}
		var input struct {
			ProfileID string `json:"profileId"`
		}
		if !decode(w, r, &input) {
			return
		}
		err := e.store.Update(r.Context(), func(s *state) error {
			if _, ok := s.WindowsProfiles[input.ProfileID]; input.ProfileID != "" && !ok {
				return errMissing
			}
			if input.ProfileID != s.DefaultWindowsProfile {
				s.DefaultWindowsProfile = input.ProfileID
				s.Audit = append(s.Audit, Event{At: time.Now().UTC(), Actor: a.name, Action: "windows_profile_default_changed", Step: input.ProfileID})
			}
			return nil
		})
		if err != nil {
			sendError(w, err)
			return
		}
		respond(w, http.StatusOK, map[string]string{"defaultProfileId": input.ProfileID})
	})
}
