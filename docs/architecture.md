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
4. Produire une image de base, puis calculer les deltas entre générations cohérentes. Un premier prototype pourra comparer des empreintes de plages. Il devra traiter les plages remises à zéro et considérer l’absence d’une base valide comme un motif de recalcul. Un bitmap d’allocation seul ne détecte pas la modification d’un bloc déjà alloué.
5. Envoyer les blocs et un manifeste versionné à un récepteur indépendant. Des adaptateurs côté destination assureront la conversion de format et la préparation du démarrage selon l’hyperviseur. La bascule exigera un dernier delta et une stratégie qui empêche les écritures concurrentes sur la source et la cible. Mesurer la durée de cette phase avant tout engagement de disponibilité.

Le premier jalon fournit l’inventaire et l’API de consultation. [Cycle de sauvegarde VSS](https://learn.microsoft.com/en-us/windows/win32/vss/overview-of-processing-a-backup-under-vss)

Le prototype de copie à chaud valide la capture d’un volume NTFS de données sous Windows Server 2025. Le fournisseur VSS actuel utilise `Win32_ShadowCopy` avec le contexte `ClientAccessible`. Le lecteur ouvre le périphérique d’instantané en lecture seule. Les fichiers RAW et delta sont transférés via HTTPS avec reprise, puis appliqués et vérifiés côté destination. La coordination des writers, la capture multivolume et la bascule restent à développer. [Laboratoire de copie à chaud](volume-copy.md) · [Transfert réseau](network-transfer.md)

## Synchronisation jusqu’à la bascule

La source continue de traiter les écritures pendant la copie initiale et les cycles de précopie. La base initiale contient le disque entier, y compris sa géométrie GPT et ses partitions d’amorçage. Pour chaque cycle, le contrôleur associe un ensemble d’instantanés à la dernière génération confirmée, transmet les deltas des volumes et attend la confirmation de leur application sur la cible. Une interruption réseau reprend à partir des données déjà vérifiées. Un changement de partitionnement doit déclencher une nouvelle validation de la base.

La réplique reste sans trafic de production pendant cette phase. Le contrôleur devra afficher l’âge de la dernière génération validée, les octets restant à transférer et la durée estimée du dernier cycle. Il ne déclenche la coupure qu’après validation de l’état de la réplique et du budget de temps. La source cesse alors d’accepter les écritures, le dernier delta est validé côté cible et le trafic bascule vers cette dernière après le contrôle applicatif.

Le prototype applique déjà un delta NTFS à une image complète GPT hors ligne. L’acquisition VSS du volume système, la coordination multivolume, la planification des cycles et la bascule restent à intégrer. [Reconstruction du disque système](system-disk.md)

Sur Proxmox, le chemin actuel reconstruit un fichier RAW, puis l’importe dans le volume LVM-thin de la VM. L’architecture cible prévoit un seul import du disque complet pour établir la réplique. Pour chaque cycle suivant, le contrôleur crée un clone inscriptible à partir de la dernière génération validée et applique directement les blocs modifiés à la partition du clone, sans fichier RAW intermédiaire ni réimport. Les blocs redevenus nuls doivent être effacés sur le clone, puisqu’ils peuvent encore référencer des données héritées.

Le contrôleur vérifie l’identité de la base, la disposition GPT et l’empreinte de la partition reconstruite avant de promouvoir le clone. La génération précédente reste disponible jusqu’à la validation. En cas d’interruption ou d’échec, le contrôleur repart de cette génération avec un nouveau clone.

La première boucle utilisera VSS et la comparaison des blocs en espace utilisateur. Mesurer le retard de la réplique et la part du temps passée à relire les blocs. Si cette relecture empêche de tenir le budget de bascule malgré un débit réseau et un stockage suffisants, évaluer un pilote de suivi des écritures dans un second temps.

## Choix du langage

Go est le langage de l’agent, de son API et de l’orchestration. PowerShell 5.1 fournit le collecteur initial. La couche native C++ reste facultative et ciblée sur les appels Win32 et COM. Les contrats de `src/agent/` et `src/vss/` décrivent respectivement le résultat d’une collecte et la durée de vie d’un ensemble d’instantanés. Aucun composant natif n’est chargé par le MVP.

Un futur fournisseur C++ pourra utiliser `DeviceIoControl` avec `IOCTL_DISK_GET_DRIVE_LAYOUT_EX` pour l’inventaire du partitionnement, et encapsuler `IVssBackupComponents` pour VSS. Son intégration devra conserver le schéma d’inventaire et les contrats Go. La gestion des handles, des appartements COM et de la libération des instantanés restera dans la couche native. [Lecture de l’agencement des partitions Win32](https://learn.microsoft.com/windows/win32/api/winioctl/ni-winioctl-ioctl_disk_get_drive_layout_ex)
