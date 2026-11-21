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

Le contrôleur devra lier chaque lot à la base, à la géométrie et à l’identifiant du cliché. Pour un même cliché, la reprise devra utiliser le dernier lot confirmé après écriture durable. Un lot dont la confirmation manque peut être rejoué aux mêmes offsets. Si le cliché a expiré, comparer les empreintes du nouveau cliché à celles du clone partiel. Cette comparaison couvre aussi les blocs qui ont retrouvé la valeur de la base depuis le premier cliché. Si son identité ou sa géométrie est incertaine, recréer le candidat à partir de la génération validée. La reprise sur clone partiel reste à qualifier. Le récepteur HTTPS et sa reprise de transfert de fichiers suivent un protocole distinct. [Transfert réseau](network-transfer.md)

### État de la validation

Un clone LVM-thin de la génération reconstruite a atteint l’écran de verrouillage Windows. Lors du cycle suivant, les premières écritures d’un nouveau delta VSS directement sur LVM-thin ont été confirmées par le journal. Le cycle a été mis en pause avant la synchronisation des régions hors VSS, la vérification finale et le démarrage du candidat. La coordination des writers et des volumes, la reprise automatisée, la planification des cycles et la bascule restent à intégrer.

La boucle de laboratoire utilise VSS et la comparaison des blocs en espace utilisateur. Mesurer le retard de la réplique et la part du temps passée à relire les blocs. Si cette relecture empêche de tenir le budget de bascule malgré un débit réseau et un stockage suffisants, évaluer un pilote de suivi des écritures dans un second temps.

## Choix du langage

Go est le langage de l’agent, de son API et de l’orchestration. PowerShell 5.1 fournit le collecteur initial. La couche native C++ reste facultative et ciblée sur les appels Win32 et COM. Les contrats de `src/agent/` et `src/vss/` décrivent respectivement le résultat d’une collecte et la durée de vie d’un ensemble d’instantanés. Aucun composant natif n’est chargé par le MVP.

Un futur fournisseur C++ pourra utiliser `DeviceIoControl` avec `IOCTL_DISK_GET_DRIVE_LAYOUT_EX` pour l’inventaire du partitionnement, et encapsuler `IVssBackupComponents` pour VSS. Son intégration devra conserver le schéma d’inventaire et les contrats Go. La gestion des handles, des appartements COM et de la libération des instantanés restera dans la couche native. [Lecture de l’agencement des partitions Win32](https://learn.microsoft.com/windows/win32/api/winioctl/ni-winioctl-ioctl_disk_get_drive_layout_ex)
