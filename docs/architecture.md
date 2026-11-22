# Architecture

## Inventaire

La CLI et l’API HTTP locale appellent `inventory.Provider` avec un délai maximal de deux minutes. Le fournisseur Windows exécute le même collecteur PowerShell 5.1 que l’entrée de commande autonome dans `src/inventory/`. Il interroge `MSFT_Disk`, `MSFT_Partition` et `MSFT_Volume` dans `root/Microsoft/Windows/Storage`. La relation `MSFT_PartitionToVolume` associe les partitions aux volumes via leur `objectId`, y compris lorsqu’un volume n’a pas de lettre. Les chemins d’accès des partitions et les volumes autonomes sont conservés.

L’identification de l’hôte et les interfaces IP proviennent des classes CIM Windows. ServerManager fournit les rôles installés, et l’inventaire logiciel lit les entrées de désinstallation des deux vues du registre machine. L’hôte et la topologie de stockage sont obligatoires. Les autres collectes se font indépendamment et signalent un échec dans `issues`. [Schéma JSON v1](../src/inventory/inventory-v1.schema.json) · [Contrat de l’API](api.md)

Les tailles et décalages sont en octets. `diskNumber` et `objectId` sont des clés de jointure dans le résultat d’une collecte. Le moteur de migration devra vérifier l’identité et la géométrie de la source avant de reprendre un transfert. Les trois requêtes sont successives. Un changement de topologie pendant la collecte peut entraîner une erreur de référence ou produire une vue transitoire. Les volumes dynamiques, les configurations multipath ou de cluster et la visibilité BitLocker nécessitent une validation dédiée avant toute prise en charge de la migration.

[Classes CIM Microsoft Storage](https://learn.microsoft.com/en-us/windows-hardware/drivers/storage/storage-management-api-classes) · [Relation partition-volume](https://learn.microsoft.com/en-us/windows-hardware/drivers/storage/msft-partitiontovolume)

## Capture et réplication prévues

1. Sélectionner et vérifier la topologie source. Identifier les volumes à capturer et les partitions de démarrage. Consigner les tailles de secteur, le partitionnement et le mode de démarrage.
2. Créer un ensemble d’instantanés via `vss.Provider`. Le futur demandeur VSS devra vérifier les writers des applications concernées et libérer les ressources après un échec. La portée d’un instantané VSS est le volume. La GPT ou MBR et les partitions hors VSS requièrent une capture ou une reconstruction distincte.
3. Ouvrir les chemins d’instantanés via `blockreader.Opener`. Les décalages du lecteur sont relatifs au volume. Fermer les lecteurs avant de libérer les instantanés.
4. Produire une image de base, puis comparer les empreintes des blocs entre générations. Émettre une écriture explicite pour une plage précédemment remplie qui a été remise à zéro. Un bitmap d’allocation seul ne détecte pas la modification d’un bloc déjà alloué.
5. Envoyer les blocs et un manifeste versionné à un récepteur indépendant. Des adaptateurs côté destination assureront la conversion de format et la préparation du démarrage selon l’hyperviseur. La bascule exigera un dernier delta et une stratégie qui empêche les écritures concurrentes sur la source et la cible. Mesurer la durée de cette phase avant tout engagement de disponibilité.

Le premier jalon fournit l’inventaire et l’API de consultation. [Cycle de sauvegarde VSS](https://learn.microsoft.com/en-us/windows/win32/vss/overview-of-processing-a-backup-under-vss)

Le prototype de copie à chaud valide la capture d’un volume NTFS de données sous Windows Server 2025. Le fournisseur VSS actuel utilise `Win32_ShadowCopy` avec le contexte `ClientAccessible`. Le lecteur ouvre le périphérique d’instantané en lecture seule. Les fichiers RAW et delta sont transférés via HTTPS avec reprise, puis appliqués et vérifiés côté destination. La coordination des writers, la capture multivolume et la bascule restent à développer. [Laboratoire de copie à chaud](volume-copy.md) · [Transfert réseau](network-transfer.md)

## Synchronisation jusqu’à la bascule

La source continue de traiter les écritures pendant la copie initiale et les cycles de précopie. La base initiale contient le disque entier, y compris sa géométrie GPT et ses partitions d’amorçage. Pour chaque cycle, le contrôleur associe les captures à la dernière génération confirmée, transmet les deltas et attend leur validation sur la cible. Une modification du partitionnement déclenche un nouvel inventaire et une vérification des plages que la génération de base peut fournir.

La réplique reste sans trafic de production pendant cette phase. Le contrôleur devra afficher l’âge de la dernière génération validée, les octets restant à transférer et la durée estimée du dernier cycle. Il ne déclenche la coupure qu’après validation de l’état de la réplique et du budget de temps. La source cesse alors d’accepter les écritures, le dernier delta est validé côté cible et le trafic bascule vers cette dernière après le contrôle applicatif.

## Réplication du disque système

Le laboratoire a capturé à chaud le disque système GPT d’un Windows Server 2025 sous VMware. Un cliché VSS de `C:` fournit les blocs NTFS et les autres régions sont lues sur le disque physique. La base de 80 Gio a été vérifiée par SHA-256 intégral et importée une fois sur la cible. La VM isolée a atteint le bureau Windows. Un premier delta sur clone RAW Btrfs a ensuite reproduit l’empreinte de la plage VSS et le fichier témoin pour 7,90 Go compressés transférés. [Reconstruction du disque système](system-disk.md)

### Générations sur LVM-thin

1. Conserver la dernière génération vérifiée hors ligne. Au début d’un cycle, créer un clone LVM-thin inscriptible avec accès exclusif en écriture pendant l’application.
2. Comparer chaque bloc de 1 Mio de la nouvelle capture aux empreintes de la base et envoyer les blocs différents par lots compressés. Le récepteur vérifie l’intégrité du lot, valide les offsets et les longueurs, applique les blocs aux offsets du disque et force leur écriture. Ce cycle utilise directement le périphérique bloc du clone LVM-thin, sans image RAW intermédiaire ni nouvel import.
3. Avant de publier le candidat, vérifier les GPT principale et de secours, l’empreinte SHA-256 de la plage VSS reconstruite et les régions lues directement sur la source. Conserver la génération précédente pendant la validation. Démarrer un clone de test isolé pour contrôler Windows et les applications tout en gardant le disque de référence hors ligne.

Un redimensionnement compatible demande un plan de plages explicite. Dans l’essai, le disque et l’offset de `C:` sont inchangés, `C:` a rétréci de 98 Mio et la partition WinRE adjacente s’est agrandie. Le script de laboratoire prévoit de relire la GPT principale et la fin du disque, qui contient les derniers 4 Kio de `C:` hors VSS, WinRE et la GPT de secours. Les plages lues hors VSS doivent rester stables et être vérifiées sur la cible. Une géométrie incompatible demande une nouvelle base compatible.

### Reprise d’un cycle interrompu

Le contrôleur devra lier chaque lot à la base, à la géométrie et à l’identifiant du cliché. Pour un même cliché, la reprise devra utiliser le dernier lot confirmé après écriture durable. Un lot dont la confirmation manque peut être rejoué aux mêmes offsets. Pour le pilote, recréer le candidat à partir de la génération validée si le cliché a expiré ou si l’identité du candidat est incertaine. Une optimisation ultérieure pourra comparer le nouveau cliché au clone partiel, y compris pour les blocs revenus à la valeur de la base. La reprise sur clone partiel reste à qualifier. Le récepteur HTTPS et sa reprise de transfert de fichiers suivent un protocole distinct. [Transfert réseau](network-transfer.md)

### État de la validation

Un clone LVM-thin de la génération reconstruite a atteint l’écran de verrouillage Windows. Lors du cycle suivant, les premières écritures d’un nouveau delta VSS directement sur LVM-thin ont été confirmées par le journal. Le cycle a été mis en pause avant la synchronisation des régions hors VSS, la vérification finale et le démarrage du candidat. La coordination des writers et des volumes, la reprise automatisée, la planification des cycles et la bascule restent à intégrer.

La boucle de laboratoire utilise VSS et la comparaison des blocs en espace utilisateur. Mesurer le retard de la réplique et la part du temps passée à relire les blocs. Si cette relecture empêche de tenir le budget de bascule malgré un débit réseau et un stockage suffisants, évaluer un pilote de suivi des écritures dans un second temps.

## Choix du langage

Go est le langage de l’agent, de son API et de l’orchestration. PowerShell 5.1 fournit le collecteur initial. La couche native C++ reste facultative et ciblée sur les appels Win32 et COM. Les contrats de `src/agent/` et `src/vss/` décrivent respectivement le résultat d’une collecte et la durée de vie d’un ensemble d’instantanés. Aucun composant natif n’est chargé par le MVP.

Un futur fournisseur C++ pourra utiliser `DeviceIoControl` avec `IOCTL_DISK_GET_DRIVE_LAYOUT_EX` pour l’inventaire du partitionnement, et encapsuler `IVssBackupComponents` pour VSS. Son intégration devra conserver le schéma d’inventaire et les contrats Go. La gestion des handles, des appartements COM et de la libération des instantanés restera dans la couche native. [Lecture de l’agencement des partitions Win32](https://learn.microsoft.com/windows/win32/api/winioctl/ni-winioctl-ioctl_disk_get_drive_layout_ex)

## Feuille de route du pilote

La première livraison couvre la migration P2V et V2V de Windows Server 2025 x64 vers Proxmox VE sur LVM-thin. Le contrôleur, sa base et le récepteur restent sur site. Le pilote cible un disque système GPT/UEFI non chiffré, des secteurs logiques de 512 octets et une géométrie stable. Windows, les données et les journaux applicatifs résident sur `C:` en NTFS. L’opérateur fixe un budget d’interruption par serveur et pilote la bascule.

| Brique disponible | Référence Git | Suite pour le pilote |
| --- | --- | --- |
| Inventaire PowerShell, CLI Go, API locale et schéma v1 | `2f4030f` | Réutiliser le fournisseur après le déploiement de l’agent et pour la préparation. |
| Capture VSS monovolume, image RAW et deltas de blocs | `97cc9aa` | Réutiliser ces primitives dans la session de réplication système. |
| Transfert HTTPS reprenable de fichiers | `996e3f5` | Conserver le transfert d’artefacts et qualifier les confirmations d’écriture directe sur périphérique bloc. |
| Reconstruction GPT et delta système hors ligne | `6de2912` | Réutiliser le lecteur GPT et les contrôles sur le chemin direct LVM-thin. |
| Démarrage isolé sur LVM-thin et relais du cycle interrompu | `9b13da3` | Terminer l’essai du delta direct, puis intégrer le chemin testé. |

### 1. Terminer le laboratoire LVM-thin

- Identifier le cliché, la géométrie et le candidat partiellement écrit. Vérifier les blocs présents avant reprise. Si le cliché a expiré ou que l’état du candidat ne peut être établi, repartir de la génération vérifiée avec une base compatible. Garder cette génération hors ligne.
- Terminer le delta et la synchronisation des régions hors VSS. Contrôler l’empreinte SHA-256 de NTFS, les deux GPT, les régions d’amorçage et de récupération et le fichier témoin. Démarrer un clone isolé et vérifier Windows, les services et une transaction applicative. Inscrire les résultats et durées dans le relais.
- Le redimensionnement de `C:` et de WinRE appartient à cet essai de laboratoire. Dans le produit pilote, un changement de géométrie bloque les deltas et demande une nouvelle base. [Relais technique](../HANDOFF.md) · [Résultats du laboratoire](system-disk.md#résultats-du-laboratoire-système)

### 2. Intégrer la réplication système

- Distribuer l’agent Go sous forme d’installateur Windows signé qui installe et démarre le service. Après installation, l’agent s’enrôle par code à usage unique et ouvre une connexion HTTPS sortante authentifiée par certificat. Conserver la CLI et le schéma d’inventaire v1. Utiliser le fournisseur VSS monovolume pour la précopie. L’opérateur confirme l’arrêt des écritures avant la capture finale.
- Utiliser l’API Proxmox pour les opérations VM et un service local pour les écritures bloc. Le service résout les volumes attribués à la migration. Il vérifie la capacité du pool et réserve l’accès exclusif au candidat LVM-thin. Conserver la génération vérifiée hors ligne pendant le cycle et démarrer les essais sur un clone distinct.
- Séparer la gestion du transfert de blocs. Le manifeste versionné associe source, cliché, géométrie, génération de base et candidat. Chaque lot porte un numéro stable, les offsets et longueurs et une empreinte SHA-256. Le récepteur confirme après validation, écriture durable et enregistrement du point de reprise. Compresser chaque lot indépendamment avec gzip avant son envoi. Le récepteur borne la décompression à la taille déclarée et vérifie le SHA-256 des données décompressées avant toute écriture. Un lot non confirmé peut être rejoué à l’identique. Si le cliché a expiré ou que l’identité du candidat est incertaine, recréer le candidat depuis la dernière génération vérifiée.
- Vérifier la plage NTFS, les deux GPT et les régions hors VSS avant de publier une génération. Rejeter les régions hors VSS qui changent pendant leur capture. Tester les coupures avant et après confirmation, le redémarrage du récepteur, l’expiration du cliché, les blocs remis à zéro, la corruption d’un lot, le changement de géométrie et la saturation du pool. La génération précédemment validée doit rester exploitable après chaque échec.

### 3. Livrer le contrôleur et le parcours Web

- Déployer sur Linux un contrôleur Go qui sert l’interface Web et l’API HTTPS `/v1`. Persister migrations, tâches, générations et audit dans PostgreSQL. Chaque opération longue retourne un identifiant. Une demande avec la même clé d’idempotence retrouve la tâche existante. Au redémarrage, réconcilier les tâches avec l’agent et le récepteur avant reprise.
- Séparer les droits de consultation, de déploiement d’agent, de réplication et de bascule. Protéger les secrets côté serveur et exclure des journaux les jetons et le contenu des disques. Tester les droits, les doubles soumissions et la reprise après redémarrage.
- **Configurer les accès Windows du job.** Dans la section **Compte administrateur local Windows**, l’opérateur peut hériter du profil par défaut du contrôleur, choisir un autre profil réutilisable ou saisir un nom d’utilisateur et un mot de passe pour le job. Le compte du job s’applique aux machines sources du lot. Une VM peut le remplacer par son propre compte. Le récapitulatif indique le profil ou la surcharge utilisés par VM et masque toujours les mots de passe. Les profils réutilisables sont réservés aux utilisateurs autorisés et les tâches n’enregistrent que leur référence. Le secret est chiffré côté serveur avec une clé conservée hors de la base. Les saisies ponctuelles restent en mémoire jusqu’au déploiement et sont libérées à sa fin. Les mots de passe sont exclus des journaux, de l’audit et des réponses de l’API.
- **Ajouter les machines et déployer les agents Windows.** L’opérateur sélectionne une source connue ou saisit le nom DNS ou l’adresse IP d’une ou plusieurs VM Windows. Le contrôleur vérifie avec le compte effectif de chaque VM l’accès à `\\hôte\ADMIN$` par SMB et copie l’installateur signé dans un dossier temporaire sous `ADMIN$`. Qualifier pour le pilote un lancement silencieux sans WinRM qui utilise uniquement les accès déjà autorisés. Limiter les modifications persistantes au service, aux fichiers et à la configuration de l’agent. Nettoyer les fichiers temporaires à la fin de l’opération. Si l’accès à distance est refusé, indiquer l’étape bloquée et permettre l’installation locale du même paquet signé. Après démarrage du service, l’agent s’enrôle et le contrôleur récupère l’inventaire. La VM est alors disponible comme source de migration.
- **Suivre le lot.** Afficher par machine les résultats de la vérification d’accès, de la copie, de l’installation, de l’enrôlement et de l’inventaire. Un échec sur une machine laisse les autres se poursuivre. Une relance vérifie d’abord si l’agent est déjà installé et enrôlé. Si une saisie ponctuelle a été libérée ou perdue lors d’un redémarrage, demander sa ressaisie pour les machines concernées. Un profil enregistré peut être réutilisé par un opérateur autorisé.
- **Préparer et répliquer.** Sélectionner la source, la VM et le stockage. Vérifier la compatibilité et l’espace. Renseigner le budget, la procédure d’arrêt des écritures, les contrôles métier et la redirection du trafic. Permettre les précopies à la demande ou planifiées. Afficher l’âge de la dernière génération validée, les octets lus, modifiés et transmis après compression, le taux de compression et les durées par phase.
- **Répéter.** Exiger une répétition isolée sous charge représentative, dans le budget. Refaire la répétition si la géométrie ou la configuration de bascule change. Bloquer la bascule si un contrôle obligatoire échoue ou que l’estimation du cycle final dépasse le budget.
- **Basculer.** Le clic sur **Basculer la VM** dans l’interface Web lance le chronomètre. L’opérateur autorise la bascule, retire la source du trafic et confirme l’arrêt des écritures. Le contrôleur applique et vérifie le delta final puis démarre la cible avec l’accès de production fermé. L’opérateur valide le service et redirige le trafic. La source reste hors trafic et sans écritures. Afficher la durée totale du clic jusqu’à l’état **Bascule terminée**. Mesurer aussi l’interruption entre la dernière transaction réussie sur la source et la première sur la cible, au même point de contrôle client.
- **Revenir à la source.** Avant l’ouverture des écritures sur la cible, confirmer son isolement et son arrêt ou son blocage en écriture avant de remettre la source en service. Journaliser l’autorisation des écritures de production sur la cible. Dès ce moment, bloquer le retour guidé et exiger une réconciliation des données.

### 4. Qualifier et publier le pilote

- Sur une installation vierge, déployer depuis l’interface Web sur une machine Windows, puis sur un lot de VM. Vérifier que le déploiement et les échecs préservent le pare-feu, l’UAC, les stratégies et les partages existants. Tester un profil hérité sur deux jobs, une surcharge propre à une VM et la ressaisie après redémarrage pour un compte ponctuel. Tester un mot de passe erroné, un partage inaccessible, une installation interrompue, la relance d’un lot partiellement terminé et l’enrôlement après une installation locale. Réussir ensuite un cas P2V et un cas V2V. Vérifier l’intégrité, le démarrage isolé, la transaction applicative, le retour avant ouverture des écritures et la bascule dans le budget.
- Relancer les tests Go, `go vet` et les tests PowerShell d’inventaire. Livrer les binaires, installateurs et procédures d’exploitation et de reprise depuis une même révision Git étiquetée. Vérifier que la branche publiée, le tag et le bundle Git pointent sur la révision livrée.
- Après le pilote, ajouter les ensembles VSS multivolumes et la validation des writers. Qualifier Windows Server 2022, 2019 puis 2016 par topologie. Traiter BIOS/MBR, Secure Boot, BitLocker, les autres géométries et destinations dans des jalons distincts. Évaluer le suivi des écritures au niveau noyau si le coût des relectures empêche de tenir les budgets mesurés.

### Option ultérieure · Agent source Linux

Prévoir un agent pour migrer des serveurs sources Linux, avec le même parcours de sélection, de déploiement et de suivi Web. Le déploiement pourra utiliser SSH authentifié, puis le gestionnaire de services de la distribution. Le support dépendra des distributions, systèmes de fichiers et méthodes de capture retenus lors de la qualification de cette option. Le pilote reste centré sur les sources Windows.
