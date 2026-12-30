# MigrationAgent-Windows

MigrationAgent-Windows est un agent Go conçu pour migrer un serveur physique Windows vers une machine virtuelle (**P2V**) ou déplacer une machine virtuelle Windows vers un autre hyperviseur (**V2V**). Il prépare les disques de destination par réplication au niveau bloc pendant que les applications tournent sur la source. La fenêtre d’interruption est réservée à l’arrêt des écritures applicatives, à la dernière synchronisation et à la remise en service sur la cible.

**Périmètre du pilote.** Windows Server **2025 x64**, sur serveur physique ou machine virtuelle, vers **Proxmox VE sur LVM-thin**. La qualification de Windows Server 2022, 2019 et 2016 suit le pilote. Voir la [feuille de route du pilote](docs/architecture.md#feuille-de-route-du-pilote). La collecte s’appuie sur des interfaces Windows et fonctionne sans accès à VMware, à Proxmox ou à un contrôleur externe.

**MVP disponible.** Inventaire en lecture seule via PowerShell 5.1, CLI Go et API HTTP locale, avec un même schéma JSON versionné. Le prototype capture un volume NTFS de données via VSS, produit une image RAW et reconstruit une nouvelle image à partir d’un delta. Les artefacts peuvent être envoyés à un récepteur HTTPS et le transfert reprend après une coupure. [Laboratoire de copie à chaud](docs/volume-copy.md) · [Transfert réseau](docs/network-transfer.md)

Le contrôleur Web suit l’inventaire, la précopie, la répétition et la bascule. Lancer `go run ./cmd/migrationcontroller -demo` pour essayer le parcours localement. Le mode réel utilise PostgreSQL, HTTPS et les adaptateurs configurés sur le site. [Contrôleur Web](docs/controller-web.md)

Les commandes delta et gpt-delta produisent des fichiers MAWDLT02. Chaque bloc modifié est stocké en gzip si cela réduit sa taille, ou en brut dans le cas contraire. Le champ storedBytes donne la taille du fichier. Les commandes apply et gpt-apply lisent également les anciens fichiers MAWDLT01.

Le rapport de création du delta indique les octets lus dans la référence (`baseBytesRead`) et dans l’image ou le cliché courant (`currentBytesRead`). `scanMilliseconds` mesure le balayage complet, avec la lecture, le calcul des empreintes, la comparaison, la compression et l’écriture des blocs modifiés. Ces mesures servent de référence pour évaluer un futur suivi des écritures.

Sous Linux, `gpt-apply-direct` applique les deux formats de delta sur un volume
logique LVM classique ou LVM-thin qui contient déjà une copie du disque GPT.
Arrêtez la VM cible et gardez l'image RAW de référence et le delta stables
pendant toute l'opération. Le volume doit avoir la même taille que la référence.

```sh
migrationagent gpt-apply-direct -disk reference.raw -partition 3 -delta windows.delta -target /dev/pve/vm-127-disk-0
```

Ajoutez `-check` pour ouvrir le volume en lecture seule et valider la cible
sans écrire. La VM cible doit aussi être arrêtée pendant ce contrôle.
Le rapport JSON indique la taille du delta, les octets à réécrire par secteurs
(`pendingBytes`), les octets écrits et les durées en millisecondes pour le contrôle,
l'écriture, la synchronisation et la vérification. Après application, il donne
aussi le SHA-256 relu sur la partition cible. L'agent regroupe les secteurs
contigus qui diffèrent et ne réécrit pas ceux qui sont déjà à jour.

Pendant le contrôle intégré à l'application, l'agent prépare les secteurs à
écrire dans un fichier temporaire privé. Sous Linux, prévoyez dans `TMPDIR`
la place pour `pendingBytes` et 16 octets par plage contiguë. Le fichier est
supprimé lorsque la commande se termine normalement ou renvoie une erreur.
`-check` ne crée pas ce fichier.

Adaptez le numéro de partition, le chemin du volume et, pour un disque à secteurs
logiques de 4 Kio, ajoutez `-sector-size 4096`. La commande vérifie le delta et
la cible avant les écritures, puis synchronise et relit la partition NTFS.
Relancez la même commande après une interruption si chaque secteur correspond
encore à la référence ou au résultat attendu.

Le parcours système a validé une base GPT/UEFI capturée à chaud, un delta NTFS sur image RAW et le démarrage isolé d’un clone LVM-thin. Le laboratoire a aussi validé l’application directe du delta au clone LVM-thin, jusqu’à l’écran de connexion Windows. [Reconstruction du disque système](docs/system-disk.md)

Le parcours visé s’inspire d’**OpenText Migrate** pour la synchronisation préalable et la bascule planifiée, et de **Veeam Agent for Microsoft Windows** pour la capture à chaud et la reconstruction d’un système complet. [OpenText Migrate](https://www.opentext.com/en/media/data-sheet/opentext-migrate-ds-en.pdf) · [Capture Veeam Agent](https://helpcenter.veeam.com/docs/agentforwindows/userguide/backup_hiw.html) · [Restauration système Veeam Agent](https://helpcenter.veeam.com/docs/agentforwindows/userguide/howto_baremetal_recovery.html)

## Déroulement de la migration

| Phase | Travail prévu | Service source |
| --- | --- | --- |
| **1. Préparer** | Inventorier les disques, les secteurs, les partitions et les volumes. Identifier le mode de démarrage, les applications, leurs volumes et les dépendances réseau. Provisionner la cible et préparer ses paramètres de démarrage. | En service |
| **2. Faire la copie initiale à chaud** | Créer l’ensemble d’instantanés VSS initial. Lire les blocs depuis cet état stable et construire une image de base côté réception. | En service, avec gel VSS temporaire des écritures pendant la création des instantanés |
| **3. Précopier les changements** | Créer de nouveaux ensembles d’instantanés. Comparer les blocs à la dernière génération validée, transférer les différences et les appliquer à la cible. Répéter jusqu’à ce que la durée estimée de la bascule respecte le budget convenu. | En service |
| **4. Synchroniser à froid** | Retirer le trafic de la source, arrêter proprement Windows et démarrer la source sous un Linux minimal. Lire les disques Windows en lecture seule, puis appliquer et vérifier le dernier delta sur la cible arrêtée. | Windows arrêté, Linux minimal actif |
| **5. Basculer le service** | Démarrer la VM, contrôler Windows et les applications, puis déplacer le trafic. Vérifier une transaction représentative depuis le réseau client. | Source maintenue hors trafic et sans écritures applicatives |

Les ensembles VSS regroupent les volumes nécessaires à un même point de capture. Lorsqu’une application répartit ses données et ses journaux sur plusieurs volumes, ils doivent figurer dans le même ensemble. La cohérence applicative dépend des writers VSS concernés et de leur état. La stratégie de capture doit préciser si un état cohérent après incident est acceptable ou si les writers sont requis. [Fonctionnement de VSS](https://learn.microsoft.com/en-us/windows-server/storage/file-server/volume-shadow-copy-service) · [Ensembles d’instantanés](https://learn.microsoft.com/en-us/windows/win32/vss/shadow-copies-and-shadow-copy-sets)

La réplication porte sur l’état persistant des disques. La VM de destination démarre Windows et les applications à partir de cet état. Les connexions et les sessions encore ouvertes au moment de la bascule relèvent du plan de remise en service.

## Réduire et mesurer l’interruption

**La précopie déplace l’essentiel du travail avant la coupure.** L’enjeu est de réduire le temps de traitement du dernier delta et de préparer à l’avance tout ce qui peut retarder le redémarrage. Provisionner la VM, vérifier le firmware et le contrôleur de disque, préparer le réseau et tester le démarrage sur une copie isolée d’une génération validée. Garder l’image répliquée hors ligne pendant l’application des deltas.

Le **moteur bloc** reste commun aux serveurs physiques et aux VM, sans dépendance au CBT d’un hyperviseur source. Pour accélérer les précopies, le plan compare le suivi ETW et les changements d’allocation à une analyse des métadonnées NTFS entre clichés VSS. Le suivi reste expérimental. La synchronisation exacte exige encore de relire tout le disque après l’arrêt de Windows. Les commandes hors ligne et le parcours actuel du contrôleur par partition restent à raccorder et à qualifier ensemble.

[Comparatif des logiciels de sauvegarde et de migration](docs/cbt-comparatif.md) · [Plan R&D et priorités](docs/windows-p2v-rd.md#ordre-des-travaux) · [Options de synchronisation](docs/architecture.md#options-pour-la-synchronisation-finale)

| Mesure de laboratoire | Utilité |
| --- | --- |
| Octets lus, modifiés et transmis par cycle | Distinguer le coût de détection, le volume du delta et la charge réseau. |
| Durées VSS en précopie, puis arrêt de Windows, amorçage de Linux, lecture, transfert et vérification Proxmox en bascule | Identifier ce qui consomme le budget d’interruption. |
| Âge de la dernière génération validée et taille des derniers deltas | Observer si la précopie rattrape la source sous une charge représentative. |
| Durée de démarrage, de remise en réseau et des contrôles applicatifs | Estimer la part de la fenêtre consacrée à la remise en service. |
| Heure de la dernière transaction réussie sur la source et de la première sur la cible | Mesurer l’interruption du point de vue des clients, au même point de contrôle. |

Avant la bascule, comparer cette estimation au budget d’interruption défini pour la charge migrée. Reporter la bascule si les deltas ne convergent pas, si la cible n’a pas confirmé la dernière génération ou si les contrôles de démarrage restent incomplets. La durée cible sera établie après mesure sur des configurations représentatives.

### Retour arrière

Maintenir une seule instance applicative autorisée à écrire pendant la bascule. Avant l’ouverture de la cible aux écritures de production, un échec permet de remettre la source en service si elle est intacte et que la cible reste isolée. Dès que la cible accepte des écritures de production, un retour vers la source nécessite une réconciliation ou une resynchronisation des données écrites sur la cible.

## Architecture prévue

| Composant | Responsabilité | État |
| --- | --- | --- |
| `cmd/migrationagent/` et `internal/api/` | Commandes de l’agent Go et API de lecture locale. | MVP disponible |
| `src/inventory/` et `internal/inventory/` | Collecteur PowerShell, schéma JSON et adaptateur Go. | MVP disponible |
| `src/agent/` et `src/vss/` | Contrats C++ pour une future couche Win32 et COM. | En-têtes de conception |
| `internal/vss/` | Création et suppression des instantanés. | Un volume NTFS de données par capture, sans writers |
| `internal/blockreader/` | Lecture alignée depuis un périphérique d’instantané Windows en lecture seule. | Disponible pour le prototype |
| `internal/replication/` | Construction de l’image de base, calcul du delta et application vérifiée. | Disponible sur des fichiers locaux |
| `internal/transport/` | Envoi des images et deltas par HTTPS, contrôle d’intégrité et reprise au dernier octet reçu. | Prototype |
| Récepteur et adaptateur de destination | Application des blocs à une image RAW ou à un clone LVM-thin et préparation de la VM. | Chemins éprouvés en laboratoire jusqu’au démarrage sur clone LVM-thin. Validation du cycle direct et intégration à l’agent à terminer. |

Chaque génération doit identifier clairement sa base, la géométrie source et les plages qu’elle modifie. Le récepteur devra valider les plages et leur intégrité avant de confirmer leur écriture durable. La reprise devra repartir du dernier point confirmé et permettre de rejouer une plage sans changer le résultat. Les zéros font partie du delta lorsqu’une plage précédemment remplie a été remise à zéro. Après un changement de géométrie, l’agent devra revalider l’inventaire et déterminer si la base reste exploitable. Une base manquante ou incompatible devra être reconstruite.

VSS capture des volumes. Une migration de disque système complet demande aussi de reproduire ou de reconstruire le partitionnement et les éléments d’amorçage. Pour le scénario GPT/UEFI, le laboratoire couvrira notamment les partitions EFI, MSR, Windows et Recovery selon la topologie source. Le démarrage sur la cible doit être validé avec son firmware, son contrôleur de stockage et les pilotes Windows appropriés. Les configurations BIOS/MBR feront l’objet de tests dédiés. [Architecture détaillée](docs/architecture.md)

## Validation du prototype

1. **Copie à chaud d’un volume de données.** Sélectionner un volume NTFS de données dédié. Garder `C:` hors du périmètre de ce premier essai afin de valider la réplication de données avant la migration système.
2. **Capture initiale et deltas.** Copier un instantané VSS vers une image RAW côté réception. Générer des écritures sur la source pendant la copie, capturer un second état et appliquer uniquement ses différences. Comparer l’image finale à l’instantané de référence, notamment pour les plages remises à zéro.
3. **Reprise et intégrité.** Interrompre le transfert contrôlé en laboratoire. Vérifier que la reprise utilise le dernier point confirmé et que l’image finale est identique à celle obtenue sans interruption.
4. **P2V système complet.** Préparer une VM amorçable, vérifier le démarrage sur un réseau isolé et répéter la bascule sous charge représentative. Mesurer le delta final, la remise en service et le retour arrière avant ouverture aux écritures.
5. **Qualification.** Mesurer les lectures source et cible du chemin RAW sous Linux minimal. Évaluer les sélections de blocs NTFS en laboratoire et le suivi natif sur une source compatible. Étendre les essais à Windows Server 2022, 2019 et 2016 après le pilote 2025.

Le cycle local a été vérifié sur un VHD NTFS jetable sous Windows Server 2025. Pour cette charge de test, quatre blocs de 1 Mio ont changé sur une image d’environ 496 Mio. L’image reconstruite a reproduit la seconde capture à l’octet près, et le fichier témoin a été relu après remontage en lecture seule. La qualification sous charge réelle reste à compléter. [Protocole d’essai du volume de données](docs/volume-copy.md) · [Résultats du laboratoire système](docs/system-disk.md#résultats-du-laboratoire-système)

Le premier prototype repose sur VSS et la comparaison de blocs en espace utilisateur. UrBackup guide l’étude des images incrémentales et de la reprise, BackupZit celle du cycle de vie VSS, et DiskClone celle du partitionnement et de l’amorçage Windows. Le chantier CBT pilote personnalisé est mis de côté au profit de l’étude des mécanismes existants décrits dans le [plan R&D P2V/V2V](docs/windows-p2v-rd.md). [Étude des références](docs/references.md)

## Installer, compiler et lancer le MVP

Pour le script, utiliser **Windows PowerShell 5.1 x64** et les composants locaux Microsoft Storage et CIM. Pour compiler l’agent, installer **Go 1.25.x** sur la machine de développement. Le binaire Go embarque le collecteur et utilise le Windows PowerShell de l’hôte. Aucune installation de service ou de pilote noyau n’est nécessaire.

Depuis la racine du dépôt, lancer directement le collecteur avec Windows PowerShell.

```powershell
powershell.exe -NoProfile -NonInteractive -File .\src\inventory\Get-MigrationInventory.ps1
```

Pour compiler et exécuter l’agent Go sur Windows, utiliser les commandes suivantes.

```powershell
New-Item -ItemType Directory -Force bin | Out-Null
go build -o bin/migrationagent.exe ./cmd/migrationagent
.\bin\migrationagent.exe inventory
```

Le rapport sort en JSON UTF-8 sur la sortie standard. Le collecteur écrit ses événements structurés sur la sortie d’erreur avec horodatage UTC, niveau, code et détails. Les codes de sortie sont `0` pour un rapport généré, `1` pour un échec de collecte et `2` pour un usage invalide de la CLI Go. Si un fournisseur Windows refuse l’accès, relancer depuis une session PowerShell ouverte en tant qu’administrateur.

### Contenu du rapport

| Champ | Informations |
| --- | --- |
| `schemaVersion` | Version du contrat JSON, actuellement `1`. |
| `host` | Libellé, version, build et architecture Windows, fabricant, modèle et classification physique, virtuelle ou indéterminée. |
| `disks` | Numéro, identifiant, capacité, tailles des secteurs logiques et physiques, style MBR/GPT et attributs du disque. |
| `partitions` | Disque, numéro, taille, décalage, type MBR/GPT, indicateurs EFI et système, points de montage et liens vers les volumes. |
| `volumes` | Identifiant, chemin, lettre éventuelle, système de fichiers, libellé, capacité et espace libre. |
| `networkAdapters` | Interfaces exposées par CIM, MAC, adresses IPv4/IPv6, sous-réseaux, passerelles, DNS et DHCP. |
| `windowsFeatures` | Rôles, services de rôle et fonctionnalités installés selon le module ServerManager. |
| `applications` | Entrées de désinstallation des vues 64 et 32 bits du registre machine, avec nom, version et éditeur. |
| `issues` | Sections complémentaires indisponibles ou non applicables. Une liste vide avec une entrée dans `issues` indique une collecte partielle. |

Les tailles et décalages sont en octets. `diskNumber` relie une partition à son disque. `volumeIds` correspond aux `objectId` des volumes exposés par CIM, y compris ceux sans lettre. La collecte est en lecture seule, y compris pour le registre des applications. [Schéma JSON v1](src/inventory/inventory-v1.schema.json)

La distinction physique/virtuel repose sur des signatures de modèle et de fabricant. Un serveur atypique est marqué `unknown`. La présence d’un hyperviseur est fournie séparément. La liste des applications couvre les installations déclarées au niveau machine. Les applications portables, les installations propres à un utilisateur et certains paquets peuvent être absents. Les requêtes de stockage sont successives et peuvent échouer si la topologie change pendant la collecte. [Modèle d’hôte CIM](https://learn.microsoft.com/en-us/windows/win32/cimwin32prov/win32-computersystem) · [Configuration réseau CIM](https://learn.microsoft.com/en-us/windows/win32/cimwin32prov/win32-networkadapterconfiguration) · [Rôles Windows](https://learn.microsoft.com/en-us/powershell/module/servermanager/get-windowsfeature?view=windowsserver2025-ps) · [Registre de désinstallation](https://learn.microsoft.com/en-us/windows/win32/msi/uninstall-registry-key)

### Consulter l’inventaire via l’API locale

L’agent peut exposer `GET /v1/health` et `GET /v1/inventory` sur `127.0.0.1:8765`. Les deux routes exigent un jeton. Fournir un jeton aléatoire via `MIGRATION_AGENT_API_TOKEN` avant de lancer le service local.

```powershell
$rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
$bytes = [byte[]]::new(32)
try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
$env:MIGRATION_AGENT_API_TOKEN = [Convert]::ToBase64String($bytes)
.\bin\migrationagent.exe serve
```

Depuis un client local disposant du même jeton, l’appel est le suivant.

```powershell
$headers = @{ Authorization = "Bearer $env:MIGRATION_AGENT_API_TOKEN" }
Invoke-RestMethod 'http://127.0.0.1:8765/v1/inventory' -Headers $headers
```

Le futur contrôleur transmettra les commandes de l’interface Web à l’agent via un canal de gestion authentifié. Le MVP expose uniquement des lectures en local. [Contrat de l’API](docs/api.md)

## Tests et qualification

```powershell
powershell.exe -NoProfile -NonInteractive -File .\tests\Inventory.Tests.ps1
go test ./...
go vet ./...
```

Les tests PowerShell utilisent des réponses simulées et vérifient notamment EFI, MBR, les montages, IPv4/IPv6, les rôles installés et le comportement en collecte partielle. Les tests Go couvrent le décodage, les relations de stockage et l’authentification de l’API.

Pour tester l’inventaire réel via HTTP sur un serveur Windows, lancer la validation d’intégration facultative.

```powershell
$env:MIGRATION_AGENT_INTEGRATION = '1'
go test -count=1 -run TestWindowsInventoryOverHTTP -v ./internal/api
```

Le collecteur a été exécuté sur **Windows Server 2025 Standard Evaluation x64**, build **26100**, avec Windows PowerShell 5.1. La qualification sur Server 2016, 2019 et 2022 reste à faire, ainsi que la validation des différentes topologies et éditions. Pour chaque essai, comparer les données à `Get-Disk`, `Get-Partition`, `Get-Volume` et `Get-WindowsFeature`, puis vérifier les montages sans lettre, les secteurs 512e/4Kn lorsque disponibles et les configurations de réseau pertinentes.
## Mettre à niveau l’agent Windows

Sur une machine où MigrationAgent est déjà installé et enrôlé, lancer le nouvel installateur en administrateur en dehors d’une capture ou d’un transfert en cours. Il arrête et désinstalle le service existant, libère les clichés VSS enregistrés par l’agent, puis installe la nouvelle version et démarre son service. Il conserve l’enrôlement et les journaux. Si le démarrage échoue, il nettoie le service et tente une seule réinstallation de la nouvelle version. Un second échec est signalé par l’installateur.

```powershell
Start-Process -Wait -FilePath .\MigrationAgent-Setup.exe -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/SP-','/NORESTART'
& "$env:ProgramFiles\MigrationAgent\migrationagent.exe" --version
Get-Service MigrationAgent
```

Une installation neuve exige toujours le fichier d’enrôlement fourni par le contrôleur.

## Construire et installer les paquets

### Paquet Windows

Sur un poste de compilation Windows avec Go 1.25.x et Inno Setup 7, compiler l'agent et créer `MigrationAgent-Setup.exe` ainsi que son empreinte SHA-256 :

```powershell
powershell.exe -NoProfile -File .\scripts\build-windows-installer.ps1 -Version 0.0.3 -Go (Get-Command go.exe).Source -Iscc 'C:\Outils\Inno Setup 7\ISCC.exe'
Get-Content .\bin\MigrationAgent-Setup.exe.sha256
```

Pour une installation neuve, fournir le fichier JSON d'enrôlement dans l'assistant, ou lancer en silencieux :

```powershell
Start-Process -Wait -Verb RunAs -FilePath .\bin\MigrationAgent-Setup.exe -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/SP-','/NORESTART','/EnrollmentFile="C:\Chemin\enrollment.json"'
```

Les mises à niveau conservent l'identité d'enrôlement et les journaux. Vérifier le service et consulter les journaux ici :

```powershell
Get-Service MigrationAgent
Get-Content "$env:ProgramFiles\MigrationAgent\State\Logs\operations.log" -Tail 50
Get-Content "$env:ProgramFiles\MigrationAgent\State\Logs\debug.jsonl" -Tail 50
```

Pour désinstaller, utiliser **Applications installées** ou l'assistant de désinstallation avec les droits administrateur. Le retrait arrête le service et libère les clichés VSS de l'agent; l'enrôlement local est révoqué puis supprimé. Les journaux Windows système et sécurité ne sont pas effacés.

### Paquet Linux du contrôleur

Compiler le contrôleur sur Linux et placer le binaire et le script d'installation dans le même répertoire. Fournir un certificat TLS et sa clé, une origine HTTPS accessible aux agents et, au premier démarrage, la configuration des hooks :

```bash
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o scripts/migrationcontroller ./cmd/migrationcontroller
sudo MIGRATION_CONTROLLER_TLS_CERT=/etc/ssl/site/controller.crt \
  MIGRATION_CONTROLLER_TLS_KEY=/etc/ssl/site/controller.key \
  MIGRATION_CONTROLLER_AGENT_ORIGIN=https://migration.example.net:8443 \
  MIGRATION_CONTROLLER_HOOKS_FILE=/etc/migrationcontroller/site-hooks.json \
  bash scripts/install-controller.sh
```

Si aucun DSN PostgreSQL n'est fourni, le script configure une base PostgreSQL locale dédiée sur Debian ou Ubuntu. Les identifiants générés sont conservés dans `/etc/migrationcontroller/controller.env` et `/etc/migrationcontroller/local-db.password`, accessibles à root et au compte de service selon le besoin. Une nouvelle exécution installe le binaire à jour et redémarre le service en conservant la base, les jobs, les certificats, les hooks et les secrets existants.

```bash
sudo journalctl -u migrationcontroller.service --since today
sudo systemctl status migrationcontroller.service
```

Le contrôleur écrit des événements structurés JSON sur stderr, recueillis par journald. Les erreurs d'installation donnent un code stable et un message opérateur; consulter `journalctl` pour le détail technique. Ne copier ni le fichier d'environnement, ni les journaux contenant des identifiants dans un ticket sans les expurger.

## Qualification ETW du suivi des écritures

La trace Windows 10 Entreprise (build 19045) a livré 924 événements Kernel-Disk d’écriture en UTC sous Windows PowerShell 5.1. Les tests Go couvrent la fragmentation du témoin, les doublons, les événements hors fenêtre ou sur un autre disque et la vérification de l’empreinte XML. Sur Windows Server 2025 Standard Evaluation (build 26100), la reprise de l’ETL a retrouvé les trois écritures du témoin (3 Mio au total). Tracerpt a signalé 143 événements traités et aucune perte. Une nouvelle capture le 8 décembre 2026 a confirmé la finalisation automatique du rapport et la concordance de son SHA-256 avec le XML. La qualification a retrouvé les trois écritures du témoin (3 Mio sur 3 Mio). Tracerpt a signalé 115 événements traités, dont 86 écritures Kernel-Disk, et aucune perte. [Procédure](docs/windows-p2v-rd.md#outil-de-qualification-etw)
