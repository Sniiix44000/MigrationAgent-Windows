# Contrôleur Web MigrationAgent

Le contrôleur sert une interface en français et une API JSON sous `/v1`. Il suit les migrations Windows vers Proxmox, les générations vérifiées, les opérations et les décisions des opérateurs.

Les durées affichées utilisent l’heure UTC publiée par `GET /v1/dashboard` (`serverTime`). Synchroniser l’horloge du serveur Linux avec NTP ; le contrôleur ne règle pas l’horloge du poste opérateur. Les écrans et les journaux opérateur présentent les instants en `Europe/Paris`.

Dans **Migrations**, sélectionner une ligne du tableau pour afficher les commandes et le suivi de la source. Les filtres permettent notamment d’isoler les opérations actives et les migrations à vérifier. Dans **Journal**, rechercher une opération par migration, identifiant ou code de diagnostic, puis ouvrir sa ligne pour consulter les événements ou télécharger le journal.

Dans la fiche de migration, ouvrir **Informations de la migration → Inventaire Windows** pour consulter l’hôte, les interfaces réseau, les disques et leurs partitions, les volumes et les alertes de collecte. Les fiches qui contiennent un ancien résumé affichent ces détails à réception d’un nouveau rapport de l’agent.

**Dernier relevé reçu** indique quand le contrôleur a obtenu cet inventaire. **Télécharger le JSON** exporte cet inventaire et les références de sa source. L’export indique si le relevé provient du mode simulation.

La vue **Groupes** permet aux rôles de bascule et administrateur de créer un groupe, modifier ses membres, planifier une bascule ponctuelle et l’annuler avant son déclenchement. La fenêtre de planification affiche les conditions du contrôleur pour chaque migration, les conflits de calendrier et les adaptateurs manquants. Actualiser relit ces conditions. Le précontrôle externe des cibles reste exécuté lors de la bascule. La planification conserve les migrations sélectionnées même si le groupe est modifié ensuite. Saisir l’heure de Paris ; les heures inexistantes au passage à l’heure d’été sont refusées et l’heure répétée propose les deux décalages UTC. À l’échéance, le contrôleur crée un job par migration et réévalue ses prérequis. La vue affiche ensuite l’étape, le résultat et le diagnostic de chaque job ainsi qu’un état agrégé de la planification. Une planification arrivée à échéance alors que le contrôleur était arrêté est marquée **Manquée**. Les étapes détaillées de bascule restent celles du parcours individuel.

Dans la fiche d’une migration, les mesures d’une opération et de la dernière génération vérifiée affichent aussi l’empreinte SHA-256 du disque entier ou l’empreinte du manifeste disque fournie par l’adaptateur. **Préparation** affiche les conditions connues du contrôleur pour la précopie, la répétition et la bascule selon les droits du compte. Actualiser relit ces conditions. Les machines et les disques sont vérifiés par les adaptateurs lors du précontrôle. Le tableau de bord suspend ses actualisations en arrière-plan et réessaie progressivement après une perte de connexion.


## Lire l’inventaire des hyperviseurs

**Développé · Qualification sur hyperviseurs réels à terminer.** La console lit les VM et les stockages Proxmox et permet de créer une VM avec un disque vierge sur LVM. L’initialisation du disque avec la référence, la définition dans l’adaptateur et le parcours de réplication restent à qualifier sur une cible réelle. [Statut par fonctionnalité](architecture.md#état-des-fonctionnalités-au-28-novembre-2026)

Avec un compte administrateur, ouvrir **Connexions**, ajouter un hyperviseur et choisir **Lire les VM**. **Configurer l’accès** permet de renseigner ou de remplacer les identifiants. **Retirer les identifiants** efface les identifiants stockés par le contrôleur et conserve la connexion. La lecture de l’inventaire reprend après configuration de nouveaux identifiants. Le contrôleur chiffre les identifiants avec la clé configurée par `MIGRATION_CONTROLLER_WINDOWS_PROFILE_KEY_FILE`.

- **Proxmox VE**. Renseigner l’origine HTTPS du cluster, par exemple `https://pve.example:8006`, puis l’identifiant complet du jeton `utilisateur@pve!inventaire` et son secret. Accorder au compte et au jeton les droits de lecture sur les VM concernées, par exemple avec le rôle `PVEAuditor`. L’inventaire affiche les VM QEMU visibles, leur identifiant, leur nœud et leur état. [Guide d’administration de Proxmox VE](https://pve.proxmox.com/pve-docs/pve-admin-guide.pdf)
- **VMware vCenter 7 à 9.1**. Renseigner l’origine HTTPS de vCenter et un compte disposant du rôle **Read-only** sur les objets à inventorier. Le contrôleur ouvre une session API, lit les VM visibles et termine la session. Il utilise l’API REST historique lorsque l’URL de session moderne est absente. [Documentation de l’API vSphere](https://developer.broadcom.com/xapis/vsphere-automation-api/latest/)

Le contrôleur vérifie le certificat HTTPS de l’hyperviseur avec son magasin de confiance système. Pour un certificat émis par une autorité interne, ajouter cette autorité au magasin du système hébergeant le contrôleur. La lecture d’un hyperviseur réel requiert une session administrateur authentifiée.

Dans **Nouvelle migration**, un administrateur peut ouvrir **Choisir ou créer une VM Proxmox**, sélectionner une connexion configurée et choisir une VM visible. Le formulaire préremplit **Cible Proxmox** au format `nœud / VM 127`. Le libellé peut être ajusté pour correspondre à la clé configurée dans l’adaptateur. Pour une saisie entièrement manuelle, effacer la sélection **Machine virtuelle**.

Sur la même connexion, **Créer une VM sur cette connexion** propose les nœuds en ligne. Choisir le nœud et renseigner le VMID, le nom, les cœurs et la mémoire. Le jeton doit disposer du droit `VM.Allocate` sur la VM à créer. Le contrôleur attend la réussite de la tâche Proxmox avant de renseigner la cible. Si la tâche a été acceptée mais que son résultat tarde, choisir **Vérifier la tâche**. Après fermeture de la fenêtre, sélectionner la même connexion et cliquer sur **Suivre la création de la VM** pour retrouver la tâche. Le navigateur conserve localement l’identifiant de connexion, l’identifiant de tâche et les paramètres non sensibles de la VM, sans identifiants d’accès. Après effacement du stockage du navigateur ou échec de la tâche, examiner son journal et le VMID dans Proxmox avant toute nouvelle demande.

Pour un disque source dont la taille est un nombre entier de Gio, choisir un stockage LVM ou LVM-thin dans **Disque système** et saisir la taille du disque entier en octets ou en Gio. Le second champ se remplit automatiquement. Par exemple, 85 899 345 920 octets donnent 80 Gio. La console refuse les conversions qui exigeraient un arrondi. Le jeton doit aussi disposer de `Datastore.AllocateSpace` sur le stockage. Le contrôleur demande une VM arrêtée avec firmware OVMF, chipset Q35, disque EFI et disque RAW vierge sur `sata0`. Pour une autre taille, choisir **Sans disque** et préparer le disque dans Proxmox à la taille exacte en octets. Avant la première précopie, garder la VM arrêtée et isolée, initialiser le disque avec la référence GPT vérifiée et renseigner la cible dans l’adaptateur. [API QEMU de Proxmox](https://github.com/proxmox/qemu-server/blob/master/src/PVE/API2/Qemu.pm)

Une fois la VM choisie ou créée, **Stockages du nœud** propose les stockages actifs configurés pour les disques de VM, avec l’espace libre lorsque Proxmox le fournit. Choisir une entrée renseigne **Stockage cible**, qui reste modifiable. Le jeton doit disposer de `Datastore.Audit` ou `Datastore.AllocateSpace` sur les stockages à afficher. Pour un disque déjà préparé, choisir le stockage qui contient ce disque, puis confirmer son emplacement et son volume dans **Disque système**. La lecture de la configuration de la VM requiert `VM.Audit`. Le choix **Association par la configuration de l’adaptateur** conserve le fonctionnement des migrations dont seul le couple VM et stockage est enregistré.

La fiche de migration affiche la taille exacte du disque système source en octets. Après enregistrement, ouvrir **Vérifier la cible**, puis **Paramètres pour l’adaptateur** sous le disque choisi. Reporter les champs affichés dans l’entrée indiquée de `proxmox-disks.json`. Si un disque a été enregistré, le contrôleur revérifie son emplacement et son volume avant la précopie ou la bascule. Le rapport compare la taille source connue à la taille configurée déclarée par Proxmox et affiche l’écart en octets. Cette indication dépend des métadonnées Proxmox. L’adaptateur confirme le disque et compare la taille du périphérique réel à celle du disque système relevée par l’inventaire Windows. Une taille source absente ou une différence bloque le précontrôle. Lancez un inventaire récent avant la précopie. Le choix du disque fait partie de la cible et se fixe à la création de la migration.

Le champ **Type de source** décrit la machine dans l’inventaire. Renseigner le nom DNS ou l’adresse IP de Windows pour le déploiement et l’enrôlement. L’agent Windows assure l’inventaire, la capture et le transfert de chaque source, physique ou virtuelle, sans accès à son hyperviseur.

Quand la cible est choisie dans le sélecteur Proxmox en mode réel, le contrôleur enregistre la connexion, le nœud et le VMID, vérifie la présence de la VM et du stockage, puis réserve le VMID pour cette connexion. Le libellé de cible doit toujours correspondre à l’entrée prévue par l’adaptateur du site. Sur une migration liée, **Vérifier la cible** relit le placement, l’état de la VM et l’espace libre. Avant une précopie ou une bascule, une VM déplacée, en marche ou un stockage indisponible interrompt le précontrôle. Si la VM a été déplacée, rétablir le placement configuré et vérifier le routage de l’adaptateur avant de relancer.

Depuis **Connexions → Lire les VM**, choisir **Utiliser comme source** sur une VM VMware ou Proxmox pour ouvrir **Nouvelle migration** avec son nom d’inventaire et le type de source préremplis. Saisir l’adresse de Windows dans **Hôte Windows source**, puis choisir la destination. Pour une machine physique ou une VM Hyper-V, ouvrir directement **Nouvelle migration** et renseigner le type de source et l’adresse Windows.

## HTTPS des agents avec une autorité privée

Le contrôleur peut joindre un certificat de confiance PEM au fichier d’enrôlement. Sur Linux, renseigner `MIGRATION_CONTROLLER_AGENT_TRUST_CERT` avec le chemin de ce certificat dans `/etc/migrationcontroller/controller.env`, puis redémarrer `migrationcontroller.service`. En lancement direct, l’option `-agent-trust-cert` accepte le même chemin. Cette option requiert `-agent-origin`. Le fichier doit contenir un seul certificat public PEM de 4 Kio maximum et être lisible par le service.

Utiliser de préférence le certificat racine autosigné d’une autorité interne qui signe le certificat HTTPS du contrôleur. Le contrôleur doit servir la chaîne intermédiaire éventuelle. Le nom DNS ou l’adresse IP configurée dans l’origine HTTPS doit figurer dans les SAN du certificat serveur. Le renouvellement du certificat serveur fonctionne avec les agents déjà déployés tant que cette chaîne remonte à la même racine. Un certificat serveur directement autosigné fonctionne aussi. Son remplacement nécessite de préparer un nouveau fichier d’enrôlement et de réenrôler les agents. Un remplacement de la racine interne nécessite la même opération.

Distribuer le fichier d’enrôlement par un canal d’administration authentifié. Installer d’abord la version de l’agent qui prend en charge ce champ. Windows conserve son magasin de confiance système. L’agent vérifie le nom et la validité du certificat HTTPS avec le certificat provisionné, pour ses propres rapports uniquement. Les fichiers d’enrôlement existants sans certificat continuent à utiliser la confiance Windows.

## Essayer le parcours sur le poste de développement

```powershell
go run ./cmd/migrationcontroller -demo -listen 127.0.0.1:8080
```

Ouvrir [le contrôleur local](http://127.0.0.1:8080). Créer un exemple, puis lancer **Lancer la précopie**, **Répéter** et **Basculer la VM**. Confirmer les étapes signalées dans l’interface. Le mode simulation utilise des données et des opérations fictives. Un exemple terminé affiche le journal et la durée entre la demande de bascule et la confirmation de mise en trafic.

Sans PostgreSQL, la démonstration garde les données en mémoire. Pour tester un redémarrage, fournir `MIGRATION_CONTROLLER_DATABASE_URL` avec une base dédiée à la simulation. Le contrôleur réserve chaque base au premier mode utilisé.

## Installation du contrôleur Linux prévue pour le pilote

Le paquet du contrôleur inclura le binaire Linux et le script `install-controller.sh`. L’installation se lancera avec `sudo bash install-controller.sh` sur une distribution prise en charge. Le script créera un compte de service dédié, installera le binaire, configurera PostgreSQL et HTTPS à partir du certificat du site, puis démarrera le service systemd et vérifiera son état. Il pourra préparer une base locale dédiée ou utiliser une base dédiée fournie. Une nouvelle exécution utilisera la configuration et la base existantes.

## Lancer le service manuellement

Compiler pour Linux avec `go build -o migrationcontroller ./cmd/migrationcontroller`. Créer une base PostgreSQL dédiée et donner au compte de service le droit de créer ses tables. Renseigner `MIGRATION_CONTROLLER_DATABASE_URL`, un certificat TLS et sa clé privée.

Renseigner au moins une des variables de mot de passe ci-dessous dans l’environnement du service. Les mots de passe doivent être distincts et comporter au moins 16 caractères. Le nom de connexion est la valeur de la colonne **Compte**. Tous les comptes autorisés peuvent consulter le journal.

| Compte | Variable | Actions |
| --- | --- | --- |
| `observe` | `MIGRATION_CONTROLLER_PASSWORD_OBSERVE` | Consultation |
| `deploy` | `MIGRATION_CONTROLLER_PASSWORD_DEPLOY` | Déploiement ou reprise de l’agent |
| `replicate` | `MIGRATION_CONTROLLER_PASSWORD_REPLICATE` | Création, inventaire, précopie et répétition |
| `cutover` | `MIGRATION_CONTROLLER_PASSWORD_CUTOVER` | Bascule et retour à la source |
| `admin` | `MIGRATION_CONTROLLER_PASSWORD_ADMIN` | Ensemble des actions |

```bash
./migrationcontroller -listen 127.0.0.1:8443 \
  -tls-cert /etc/migrationcontroller/tls.pem \
  -tls-key /etc/migrationcontroller/tls.key \
  -hooks /etc/migrationcontroller/hooks.json \
  -agents /etc/migrationcontroller/agents.json
```

Le service tourne avec une seule instance par base. Le navigateur utilise l’authentification HTTP Basic sous TLS. Sauvegarder la base PostgreSQL et les fichiers de configuration séparément.

## Raccorder les opérations du site

Le fichier `agents.json` associe la valeur exacte du champ **Source Windows** à un point d’accès d’inventaire approuvé par l’administrateur.

```json
{
  "windows-lab": {
    "origin": "https://windows-lab.example",
    "tokenFile": "/etc/migrationcontroller/secrets/windows-lab.token"
  }
}
```

Le contrôleur appelle `GET /v1/inventory` avec le jeton de l’agent, vérifie le certificat avec les autorités du système et affiche les vérifications de base du pilote. L’agent actuel écoute en boucle locale. L’origine HTTPS configurée doit relayer cette API sur un réseau d’administration.

Le fichier `hooks.json` associe chaque phase automatique ci-dessous à un chemin absolu vers un exécutable administré côté serveur. Plusieurs phases peuvent pointer vers le même exécutable. Le contrôleur exécute directement ce chemin, sans interpréter les champs de migration dans une commande shell. L’absence d’un exécutable bloque le démarrage du parcours concerné.

| Parcours | Phases automatiques attendues |
| --- | --- |
| Déploiement | `check_agent_access`, `copy_installer`, `install_agent`, `verify_enrollment` |
| Précopie | `preflight`, `capture`, `transfer`, `apply`, `verify` |
| Répétition | `prepare_rehearsal`, `rehearse_delta`, `boot_rehearsal`, `stop_rehearsal` |
| Bascule | `check_cutover`, `capture_final`, `transfer_final`, `apply_final`, `verify_final`, `boot_target` |
| Retour | `isolate_target` |

L’adaptateur lit un objet JSON sur son entrée standard avec `migration`, `jobId`, `kind` et `phase`. Les seules étapes de déploiement reçoivent aussi `credentials`. Le contrôleur garde ces identifiants Windows en mémoire pendant le déploiement et les libère à la fin. L’adaptateur doit également traiter ces valeurs comme temporaires.

Un code de sortie nul confirme la phase. La sortie standard peut contenir un seul objet JSON avec les champs `bytesRead`, `bytesChanged`, `bytesSent`, `bytesWritten`, `partitionTailBytes` et `sha256`. Les phases `verify` et `verify_final` doivent renvoyer le SHA-256 vérifié. `check_cutover` doit donner `estimatedDowntimeMillis` après vérification des prérequis du site, de l’isolement et de la génération. Au-delà du budget, la tâche échoue avant de demander le blocage des écritures source. Sur une sortie en échec, le contrôleur traduit uniquement les valeurs de `errorCode` qu’il connaît. Le contrôleur ne conserve ni la sortie brute ni la sortie d’erreur des exécutables.

Mettre à jour l’adaptateur Proxmox et son binaire Linux `migrationagent` avant d’utiliser une migration avec un disque système enregistré. Quand l’entrée `migration.proxmoxTarget.disk` est présente, l’adaptateur doit comparer `slot` et `volume` avec sa configuration et confirmer le disque dans `verifiedTargetDisk` avec ces deux champs en sortie de `preflight` et de `check_cutover`. Le contrôleur interrompt la phase si la confirmation manque ou diffère. Le script fourni utilise `gpt-info -target` en lecture seule pour vérifier les deux GPT, la présence de la partition système configurée et la taille du disque si l’inventaire source la fournit. Un échec s’affiche sous `DISK_UNPREPARED`. Les adaptateurs qui délèguent au script doivent transmettre sa confirmation au contrôleur.

Les adaptateurs du site doivent associer les sources, cibles et stockages déclarés à des ressources autorisées côté serveur. Ils peuvent appeler les commandes `capture`, `send`, `gpt-apply-direct` et les contrôles Proxmox existants. Le raccordement réel, y compris le paquet d’installation Windows, les scripts de capture et l’isolement des VM, doit être qualifié avec les accès et la topologie du site.

### Application sur un volume LVM Proxmox

Le script [proxmox-disk-hook.py](../scripts/proxmox-disk-hook.py) implémente les contrôles `preflight` et `check_cutover`, l’application et la vérification LVM, le démarrage isolé, l’arrêt avant retour et les quatre phases de répétition. Installer le script comme exécutable sur le nœud Proxmox, ou appeler ce script avec un adaptateur distant administré. Les phases prises en charge dans `hooks.json` pointent vers cet exécutable. L’identité d’exécution doit pouvoir consulter, démarrer et arrêter les VM de laboratoire autorisées avec `qm`, résoudre leur volume avec `pvesm` et ouvrir leur périphérique LVM.

`/etc/migrationcontroller/proxmox-disks.json` fixe les associations autorisées. La clé dans `targets` est la valeur du champ **Cible Proxmox**. Dans **Vérifier la cible**, ouvrir **Paramètres pour l’adaptateur** sous le disque système concerné, puis reporter les quatre champs affichés dans l’entrée indiquée. Compléter les autres champs selon la source et la configuration du site.

```json
{
  "agent": "/usr/local/bin/migrationagent",
  "targets": {
    "proxmox-lab / VM 127": {
      "source": "windows-lab",
      "connectionId": "identifiant-de-la-connexion-proxmox",
      "vmid": 127,
      "slot": "sata0",
      "volume": "F-SSD02:vm-127-disk-0",
      "partition": 3,
      "staging": "/srv/migration/lab-windows",
      "cutoverMinimumSeconds": 1200,
      "isolatedNetworks": [],
      "rehearsal": {
        "vmid": 901,
        "slot": "sata0",
        "volume": "F-SSD02:vm-901-disk-0",
        "storage": "F-SSD02",
        "isolatedNetworks": []
      }
    }
  }
}
```

Pour une cible associée depuis l’inventaire Web, relever l’**Identifiant de connexion** dans **Vérifier la cible** et le reporter dans `connectionId`. Exécuter l’adaptateur sur le nœud associé. Avant d’accéder à la VM ou au disque, l’adaptateur compare cet identifiant, le VMID configuré et le nœud Proxmox local aux valeurs enregistrées dans la migration. En cas d’écart, le journal affiche `TARGET_BINDING`. Renseigner `connectionId` dans les entrées déjà utilisées par des migrations liées avant de mettre l’adaptateur à jour. Les cibles saisies manuellement continuent à utiliser la clé de cible et les contrôles de disque existants.

La phase de transfert publie dans `staging/<jobId>/` les fichiers locaux de cette tâche et un manifeste `disk.json` contenant `jobId`, `kind` (`precopy` ou `cutover`), `reference`, `delta`, `sha256`, `baseSHA256` et `baseGenerationJobId`. Les noms `reference` et `delta` désignent des fichiers dans ce répertoire. Les deux empreintes identifient la partition reconstruite et sa base. Le répertoire est réservé au service de transfert et les fichiers publiés restent stables pendant l’application et la vérification.

L’adaptateur exige une VM arrêtée, sans verrou Proxmox et avec le disque configuré toujours rattaché au même emplacement. Il refuse les changements en attente, les périphériques non gérés, le démarrage automatique et la gestion HA. La liste `isolatedNetworks` associe les couples `{"bridge":"vmbr9","tag":"42"}` expressément approuvés. Pour un réseau sans VLAN, utiliser `"tag":null`. Avec une liste vide, chaque carte virtuelle doit être déconnectée. Le précontrôle de précopie et de bascule vérifie aussi la présence de l’agent d’écriture exécutable et du répertoire de préparation sur Proxmox avant toute capture. L’agent vérifie le SHA-256 attendu avant la première écriture, ouvre le périphérique en exclusivité et relit l’empreinte après synchronisation. La phase suivante refait le contrôle en lecture seule et exige zéro secteur restant à corriger.

Préparer la VM de répétition arrêtée avec une copie du disque de **départ** de la dernière précopie vérifiée. L’adaptateur exige un VMID et un volume distincts de la cible principale. Avant la première écriture, l’agent vérifie le SHA-256 de la partition de départ. Il rejoue le delta complet et relève les octets écrits pendant la répétition, y compris lorsque la précopie a dû reprendre après une interruption. Utiliser une précopie contenant des secteurs modifiés. Le contrôleur démarre la copie isolée et l’arrête après la validation de service. Restaurer le disque de départ avant une nouvelle répétition. L’estimation de la bascule reprend cette durée, ajoute celle de la capture et du transfert de la dernière précopie, puis applique le minimum configuré. Vérifier que le minimum reflète les conditions de la bascule. Une répétition locale ne mesure pas à elle seule la coupure réelle.

### Capture VSS et transfert du delta Windows

Les phases `capture`, `capture_final`, `transfer` et `transfer_final` peuvent pointer vers `windows-replication-hook.py`. Installer `stage-windows-transfer.py` à côté de cet exécutable. Sur le serveur exécutant l’adaptateur, associer chaque cible à sa source et aux répertoires du récepteur dans `/etc/migrationcontroller/windows-replication.json`.

```json
{
  "targets": {
    "proxmox-lab / VM 127": {
      "source": "windows-lab",
      "sshHost": "windows-lab-capture",
      "receiver": "/srv/migration/receive",
      "staging": "/srv/migration/lab-windows"
    }
  }
}
```

Configurer l’alias SSH sous l’identité du service. Enregistrer la clé d’hôte vérifiée dans son fichier `known_hosts`. Restreindre la clé cliente à une commande forcée qui lance `windows-capture-hook.ps1` avec PowerShell 7 sur Windows, sans terminal ni redirection de ports. Le script reçoit le JSON de la tâche sur son entrée standard.

Sur Windows, placer `capture-hook.json` dans `%ProgramData%\MigrationAgent`. Les champs requis sont `source`, `agent` (chemin absolu de l’agent), `volume` (par exemple `C:`), `basePartition` (image RAW de la partition de référence), `baseSHA256` (SHA-256 de cette partition), `referenceSHA256` (SHA-256 de l’image **disque GPT entière**), `workRoot` (répertoire sur un autre volume), `endpoint` (origine HTTPS du récepteur), `ca` (certificat de confiance) et `tokenFile` (fichier de jeton réservé au compte de capture).

Avant le premier cycle, publier le disque GPT de référence dans le récepteur HTTPS avec `migrationagent send`. Il doit contenir la même partition que `basePartition` et représenter la génération de départ présente sur la cible. Chaque précopie prépare ensuite une partition RAW locale sur Windows et un disque GPT RAW sur le nœud Proxmox. Le cycle suivant prend ces références uniquement après la validation de la génération dans le contrôleur. Prévoir de l’espace pour ces images locales et conserver les générations utilisées en cours. La bascule finale utilise la dernière référence validée et ne génère pas ces deux nouvelles images.

`migrationagent gpt-partition-hash -disk reference.raw -partition 3` permet de comparer l’empreinte de la partition du disque GPT à celle de `basePartition` avant d’enregistrer leurs références. `referenceSHA256` est l’empreinte renvoyée par `send` pour le disque entier.

Le transfert produit un reçu lié à la tâche. L’adaptateur Linux prépare le manifeste attendu par le raccordement Proxmox à partir des fichiers terminés du récepteur. Le récepteur et le répertoire d’application doivent être sur le même système de fichiers pour permettre les liens physiques. Une relance du transfert réutilise les fichiers déjà publiés. Une nouvelle capture exige une nouvelle tâche si le delta a déjà été publié.

Les tests Windows `tests/NTFSTail.Integration.ps1` et `tests/WindowsReplication.Integration.ps1` utilisent des VHD de test. Le premier crée la fixture. Le second en prend une copie, démarre un récepteur HTTPS sur la boucle locale et vérifie deux précopies, le delta final et la relance des transferts. Les scripts demandent PowerShell 7 et une session élevée. Le second prend aussi le chemin de Python et d’OpenSSL en paramètres.

Sur la source du labo, la partition GPT 3 fait 84 729 135 104 octets et Windows expose 84 729 131 008 octets pour le volume `C:`, soit 20 685 823 clusters de 4 096 octets. Les huit secteurs logiques restants contiennent sept secteurs à zéro et une copie du secteur d’amorçage NTFS. La commande `snapshot-info -snapshot <périphérique VSS>` a mesuré directement le cliché conservé à 84 729 135 104 octets et confirmé que son dernier secteur est lisible et identique au secteur d’amorçage principal. L’écart concerne ici la taille du volume montée par Windows. Déterminer la taille de capture depuis le périphérique VSS.

Pour un périphérique VSS qui expose réellement un cluster de moins que la partition de référence, `capture -base ... -complete-ntfs-tail` accepte la géométrie validée par les deux secteurs d’amorçage et une fin de référence composée de zéros suivis d’une copie NTFS exacte. Il copie le secteur d’amorçage du cliché dans la position de secours. Ce comportement est désactivé par défaut. Activer `completeNTFSTail` dans le fichier Windows seulement si les mesures du périphérique justifient son utilisation.

## Décisions et reprise

Dans **Choisir ou créer une VM Proxmox**, la section **Réseau configuré** apparaît à la sélection de la VM. **Actualiser les VM** relit aussi le réseau de la VM sélectionnée. Après l’enregistrement, ces informations restent accessibles dans **Contrôle de la cible Proxmox**. La console affiche les interfaces, leur pont, leur VLAN éventuel et l’état configuré du lien. Pour une lecture avec un jeton restreint, vérifier le droit `VM.Audit` sur la VM cible. Pour confirmer l’isolement, vérifier aussi le pont et ses raccordements dans Proxmox.

Dans **Créer une VM Proxmox**, laisser **Sans carte réseau** ou choisir un pont actif visible par le jeton sur le nœud sélectionné. Le contrôleur vérifie à nouveau le pont avant d’envoyer la demande. Avec un pont, il ajoute une carte VirtIO dont le lien est désactivé. La VM reste à l’arrêt. Vérifier le résultat de la tâche et l’état du lien dans **Réseau configuré**. [API réseau Proxmox](https://github.com/proxmox/pve-manager/blob/master/PVE/API2/Network.pm)

Le **Journal des opérations** conserve le code de diagnostic et le message de chaque étape en échec ou interrompue. Une reprise réussie retire l’alerte de la tâche active et conserve ces événements dans le journal Web et son export texte. Les codes connus des adaptateurs sont traduits par le contrôleur. Le journal technique de systemd utilise les identifiants de tâche et de phase pour retrouver les entrées correspondantes.

- Le chronomètre de la bascule commence à l’acceptation de la demande par le serveur. La durée s’arrête après confirmation de la mise en trafic. Saisir les heures de la dernière transaction source et de la première transaction cible pour calculer séparément l’interruption côté client.
- Une étape interrompue pendant un redémarrage, ou un échec lors d’un transfert, d’une application, d’une vérification ou d’une opération VM, passe à **À réconcilier**. Vérifier l’état de l’agent, du récepteur et de la VM avant d’autoriser la réexécution. Retenter le transfert de la même tâche réutilise son delta existant. Une tâche en attente de confirmation conserve sa position.
Dans le **Journal des opérations**, ouvrir **Historique des modifications** pour consulter l’audit par page. Le filtre de migration s’applique à cet historique et le type de modification peut être choisi séparément. Avec une migration sélectionnée dans le journal, **Télécharger le dossier de la migration** exporte en JSON l’état, les opérations, leurs mesures et l’audit de cette migration. Le même dossier est disponible dans **Informations de la migration**. Le rapport exclut les identifiants d’accès et le contenu des procédures de bascule. L’inventaire Windows détaillé dispose de son propre téléchargement.

- En cas d’échec après l’isolement de la source et avant l’ouverture des écritures cible, le parcours de retour demande d’isoler la cible puis de rétablir la source. Après l’ouverture des écritures cible, une réconciliation des données est requise.
- Après un retour à la source ou l’abandon d’une application déjà commencée, le contrôleur invalide la génération cible. Remettre le candidat à l’état du disque de référence avant de lancer une nouvelle précopie. Conserver les artefacts de la tâche interrompue tant que leur application est susceptible d’être reprise.
- Une demande de tâche utilise un en-tête `Idempotency-Key`. Renvoyer la même clé avec le même compte, la même migration et le même type d’opération retrouve la tâche existante.

## Parcours prévu pour ajouter une source Windows

La vue **Déploiements** permet de préparer un lot à partir des sources déjà configurées. Chaque source garde sa propre tâche et son journal. Le compte du lot peut être remplacé pour une VM. Une machine déjà enrôlée reste visible dans le suivi.

La commande d’installation Linux crée la clé des profils dans `/etc/migrationcontroller/windows-profiles.key` et la conserve aux mises à niveau. Pour un lancement manuel, utiliser `-windows-profile-key` avec un fichier contenant une clé de 32 octets encodée en base64. Conserver ce fichier séparément de la sauvegarde PostgreSQL et le restaurer avec la base correspondante. Dans **Déploiements → Profils Windows**, le compte administrateur du contrôleur crée les profils et désigne celui utilisé par défaut.

1. Dans la configuration du job, choisir **Ajouter une machine** et saisir le nom DNS ou l’adresse IP de la VM source. Ajouter les autres machines du lot de la même façon. Une machine déjà enrôlée peut être sélectionnée dans la liste des sources.
2. Dans **Compte administrateur local Windows**, garder **Hériter du profil par défaut**, sélectionner un profil enregistré ou renseigner un nom d’utilisateur et un mot de passe pour le job. Toutes les VM du lot héritent de ce choix. Pour un compte différent sur une VM, choisir **Utiliser un compte spécifique** sur sa ligne. Le récapitulatif indique le compte effectif par VM et masque le mot de passe.
3. Lancer **Déployer l’agent**. Le contrôleur vérifie l’accès SMB à `ADMIN$`, contrôle le SHA-256 du paquet approuvé et copie `MigrationAgent-Setup.exe`. La phase `install_agent` déclenche l’installation silencieuse par un mécanisme sans WinRM, à qualifier sur les accès déjà autorisés. Le déploiement conserve les paramètres du pare-feu, de l’UAC, des stratégies et des partages Windows. Seuls le service, les fichiers et la configuration de l’agent sont ajoutés durablement. Le paquet temporaire est supprimé à la fin de l’opération.
4. Suivre le résultat par VM. Si les accès existants empêchent la copie ou le lancement, l’interface indique l’étape bloquée. L’opérateur peut corriger le compte et relancer la VM concernée, ou installer localement le même EXE. La machine devient disponible comme source après l’enrôlement de l’agent et la remontée de son inventaire. Après une interruption pendant la vérification de l’enrôlement HTTPS, reprendre cette étape depuis l’interface. Le contrôleur attend le rapport authentifié de l’agent sans demander à nouveau le compte Windows.

Un administrateur configure les profils réutilisables et désigne le profil par défaut. Le mot de passe du profil est chiffré côté serveur et sa clé est conservée hors de la base. Les tâches référencent le profil, les saisies ponctuelles sont temporaires et les mots de passe sont exclus des réponses de l’API, de l’audit et des journaux.

### Retirer l’agent d’une VM

Après la fin des opérations qui utilisent l’agent, retirer l’enrôlement dans le contrôleur et révoquer l’identité de l’agent. Le désinstallateur Inno Setup, disponible aussi en mode silencieux, arrête et supprime le service, libère les clichés VSS créés par l’agent et retire ses fichiers, sa configuration, ses journaux applicatifs et ses secrets locaux. Les journaux système et d’audit gérés par Windows sont conservés.
