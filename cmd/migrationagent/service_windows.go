package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"migrationagent-windows/internal/diagnostics"
	"migrationagent-windows/internal/enrollment"
	"migrationagent-windows/internal/inventory"
	"migrationagent-windows/internal/vss"
)

const windowsServiceName = "MigrationAgent"

type serviceConfiguration struct {
	enrollment.Configuration
	Identity string `json:"identity"`
}

func serviceStateDirectory() (string, error) {
	binary, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(binary), "State"), nil
}

func runService(ctx context.Context, args []string, stderr io.Writer, provider inventory.Provider) int {
	state, err := serviceStateDirectory()
	if err == nil {
		switch {
		case args[0] == "service" && len(args) == 1:
			err = svc.Run(windowsServiceName, agentService{state: state, provider: provider})
		case args[0] == "install-service" && (len(args) == 1 || len(args) == 2):
			var source string
			if len(args) == 2 {
				source = args[1]
			}
			err = installService(ctx, state, source)
		case args[0] == "remove-service" && len(args) == 1:
			err = removeService(ctx)
		case args[0] == "upgrade-service" && len(args) == 2:
			err = upgradeService(ctx, args[1])
		default:
			fmt.Fprintln(stderr, "[SERVICE_ARGUMENTS_INVALID] Vérifier les paramètres du service.")
			return 2
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "[WINDOWS_SERVICE_ERROR] %s\n", err)
		return 1
	}
	return 0
}

func installService(ctx context.Context, state, source string) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	return installServiceAt(ctx, binary, state, source)
}

func installServiceAt(ctx context.Context, binary, state, source string) error {
	manager, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("Ouvrir le gestionnaire de services avec les droits administrateur (%w).", err)
	}
	defer manager.Disconnect()
	current, err := manager.OpenService(windowsServiceName)
	if err == nil {
		defer current.Close()
		if err = checkServiceOwner(current, binary); err != nil {
			return err
		}
		status, err := current.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Running {
			if source != "" {
				return errors.New("Le service est déjà installé. Désinstaller l’agent avant de l’enrôler avec un nouveau code.")
			}
			return nil
		}
		if status.State != svc.Stopped {
			return errors.New("Le service change d’état. Réessayer après la fin de l’opération.")
		}
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return err
	}

	configFile := filepath.Join(state, "enrollment.json")
	if source != "" {
		config, err := readServiceConfiguration(source)
		if err != nil || !enrollment.ValidSecret(config.Code) || config.Identity != "" {
			return errors.New("Le fichier d’enrôlement est invalide. En générer un depuis le contrôleur.")
		}
		config.Identity = enrollment.Secret()
		if err = writeServiceConfiguration(configFile, config); err != nil {
			return err
		}
	} else if _, err = readServiceConfiguration(configFile); err != nil {
		return errors.New("Le fichier d’enrôlement est requis pour cette installation.")
	}
	created := current == nil
	if created {
		current, err = manager.CreateService(windowsServiceName, binary, mgr.Config{
			StartType: mgr.StartAutomatic, DisplayName: "MigrationAgent",
			Description: "Agent temporaire de migration Windows",
		}, "service")
		if err != nil {
			return err
		}
		defer current.Close()
	}
	if err = current.Start(); err == nil {
		err = waitForService(ctx, current, svc.Running)
	}
	if err != nil && created {
		_, _ = current.Control(svc.Stop)
		_ = current.Delete()
	}
	return err
}

func removeService(ctx context.Context) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	return removeServiceAt(ctx, binary)
}

func removeServiceAt(ctx context.Context, binary string) error {
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	current, err := manager.OpenService(windowsServiceName)
	if err == nil {
		defer current.Close()
		if err = checkServiceOwner(current, binary); err != nil {
			return err
		}
		if _, err = current.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return err
		}
		if err = waitForService(ctx, current, svc.Stopped); err != nil {
			return err
		}
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return err
	}
	if err = vss.RemoveOwnedSnapshotsAt(ctx, filepath.Join(filepath.Dir(binary), "State")); err != nil {
		return fmt.Errorf("Libérer les clichés VSS enregistrés par l’agent (%w).", err)
	}
	if current != nil {
		return current.Delete()
	}
	return nil
}

func checkServiceOwner(service *mgr.Service, binary string) error {
	config, err := service.Config()
	if err != nil {
		return err
	}
	arguments, err := windows.DecomposeCommandLine(config.BinaryPathName)
	if err != nil || len(arguments) != 2 || !strings.EqualFold(filepath.Clean(arguments[0]), filepath.Clean(binary)) || arguments[1] != "service" {
		return errors.New("Un service MigrationAgent appartient à un autre emplacement. Vérifier son installation.")
	}
	return nil
}

func waitForService(ctx context.Context, service *mgr.Service, expected svc.State) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		status, err := service.Query()
		if err != nil || status.State == expected {
			return err
		}
		if expected == svc.Running && status.State == svc.Stopped {
			return errors.New("Le service s’est arrêté au démarrage. Consulter les journaux de l’agent.")
		}
		select {
		case <-ctx.Done():
			return errors.New("Le service n’a pas atteint l’état attendu avant expiration du délai.")
		case <-tick.C:
		}
	}
}

type agentService struct {
	state    string
	provider inventory.Provider
}

func (a agentService) Execute(_ []string, requests <-chan svc.ChangeRequest, statuses chan<- svc.Status) (bool, uint32) {
	statuses <- svc.Status{State: svc.StartPending}
	name := filepath.Join(a.state, "enrollment.json")
	config, err := readServiceConfiguration(name)
	if err != nil || !enrollment.ValidSecret(config.Identity) {
		a.log("service", "ENROLLMENT_CONFIG_INVALID", "Le fichier d’enrôlement du service est invalide.", 0)
		return true, 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.reportInventories(ctx, name, config)
	}()
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	statuses <- running
	for request := range requests {
		switch request.Cmd {
		case svc.Interrogate:
			statuses <- running
		case svc.Stop, svc.Shutdown:
			statuses <- svc.Status{State: svc.StopPending, WaitHint: 30000}
			cancel()
			<-done
			a.log("service", "SERVICE_STOPPED", "Service arrêté.", 0)
			return false, 0
		}
	}
	return false, 0
}

func (a agentService) reportInventories(ctx context.Context, name string, config serviceConfiguration) {
	a.log("service", "SERVICE_STARTED", "Service démarré.", 0)
	roots, err := enrollment.TrustPool(config.TrustPEM)
	if err != nil {
		a.log("enrollment", "ENROLLMENT_TRUST_INVALID", "Certificat provisionné invalide. Télécharger un fichier d’enrôlement à jour.", 0)
		return
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	defer transport.CloseIdleConnections()
	client := http.Client{
		Transport:     transport,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for ctx.Err() == nil {
		delay := 15 * time.Second
		if a.report(ctx, &client, &config) {
			delay = 5 * time.Minute
			if config.Code != "" {
				cleared := config
				cleared.Code = ""
				if writeServiceConfiguration(name, cleared) == nil {
					config = cleared
				} else {
					a.log("enrollment", "ENROLLMENT_STATE_WRITE_FAILED", "Impossible de mettre à jour la configuration d’enrôlement.", 0)
				}
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (a agentService) report(ctx context.Context, client *http.Client, config *serviceConfiguration) bool {
	start := time.Now()
	a.log("inventory", "INVENTORY_STARTED", "Collecte de l’inventaire.", 0)
	collectCtx, cancel := context.WithTimeout(ctx, inventory.CollectionTimeout)
	data, err := a.provider.Collect(collectCtx)
	cancel()
	if err != nil {
		a.log("inventory", "INVENTORY_COLLECTION_FAILED", "Inventaire indisponible. Vérifier les droits et les services Windows.", time.Since(start))
		return false
	}
	report := enrollment.Report{MigrationID: config.MigrationID, Inventory: data}
	status, err := sendAgentReport(ctx, client, config.Origin, config.Identity, report)
	if err == nil && status == http.StatusUnauthorized && config.Code != "" {
		report.Identity = config.Identity
		status, err = sendAgentReport(ctx, client, config.Origin, config.Code, report)
	}
	if err != nil {
		a.log("enrollment", "CONTROLLER_CONNECTION_FAILED", "Contrôleur inaccessible. Vérifier le réseau et le certificat HTTPS.", time.Since(start))
		return false
	}
	if status != http.StatusNoContent {
		a.log("enrollment", "AGENT_REPORT_REFUSED", "Le contrôleur a refusé le rapport. Vérifier l’état ou l’expiration de l’enrôlement.", time.Since(start))
		return false
	}
	a.log("inventory", "INVENTORY_REPORTED", "Inventaire transmis et identité confirmée par le contrôleur.", time.Since(start))
	return true
}

func sendAgentReport(ctx context.Context, client *http.Client, origin, token string, report enrollment.Report) (int, error) {
	body, err := json.Marshal(report)
	if err != nil {
		return 0, err
	}
	if len(body) > enrollment.MaxReport {
		return 0, errors.New("inventory report exceeds the size limit")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+enrollment.ReportPath, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func (a agentService) log(step, code, message string, elapsed time.Duration) {
	_ = diagnostics.Write(filepath.Join(a.state, "Logs"), "agent", step, code, message, elapsed)
}

func readServiceConfiguration(file string) (serviceConfiguration, error) {
	config := serviceConfiguration{}
	source, err := os.Open(file)
	if err != nil {
		return config, err
	}
	defer source.Close()
	decoder := json.NewDecoder(io.LimitReader(source, 8193))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&config); err != nil || decoder.Decode(new(any)) != io.EOF || config.MigrationID == "" {
		return config, errors.New("invalid enrollment configuration")
	}
	config.Origin, err = enrollment.HTTPSOrigin(config.Origin)
	if err != nil {
		return config, err
	}
	_, err = enrollment.TrustPool(config.TrustPEM)
	return config, err
}

func writeServiceConfiguration(name string, config serviceConfiguration) error {
	file, err := os.CreateTemp(filepath.Dir(name), "enrollment-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(config)
	if closeErr := file.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}
