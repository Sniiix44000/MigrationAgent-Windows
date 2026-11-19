# Architecture

## Inventaire

La CLI appelle `inventory.Provider` avec un délai maximal de deux minutes. Sous Windows, le fournisseur lance Windows PowerShell avec un script embarqué qui interroge `MSFT_Disk`, `MSFT_Partition` et `MSFT_Volume` dans `root/Microsoft/Windows/Storage`. La relation `MSFT_PartitionToVolume` associe les partitions aux volumes via leur `objectId`, y compris lorsqu’un volume n’a pas de lettre. Les chemins d’accès des partitions et les volumes autonomes sont conservés.

Les tailles et décalages sont en octets. `diskNumber` et `objectId` sont des clés de jointure dans le résultat d’une collecte. Le moteur de migration devra vérifier l’identité et la géométrie de la source avant de reprendre un transfert. Les trois requêtes sont successives. Un changement de topologie pendant la collecte peut entraîner une erreur de référence ou produire une vue transitoire. Les volumes dynamiques, les configurations multipath ou de cluster et la visibilité BitLocker nécessitent une validation dédiée avant toute prise en charge de la migration.

[Classes CIM Microsoft Storage](https://learn.microsoft.com/en-us/windows-hardware/drivers/storage/storage-management-api-classes) · [Relation partition-volume](https://learn.microsoft.com/en-us/windows-hardware/drivers/storage/msft-partitiontovolume)

## Capture et réplication prévues

1. Sélectionner et vérifier la topologie source. Identifier les volumes à capturer et les partitions de démarrage. Consigner les tailles de secteur, le partitionnement et le mode de démarrage.
2. Créer un ensemble d’instantanés via `vss.Provider`. Le futur demandeur VSS devra vérifier les writers des applications concernées et libérer les ressources après un échec. La portée d’un instantané VSS est le volume. La GPT ou MBR et les partitions hors VSS requièrent une capture ou une reconstruction distincte.
3. Ouvrir les chemins d’instantanés via `blockreader.Opener`. Les décalages du lecteur sont relatifs au volume. Fermer les lecteurs avant de libérer les instantanés.
4. Produire une image de base, puis calculer les deltas entre générations cohérentes. Un premier prototype pourra comparer des empreintes de plages. Il devra traiter les plages remises à zéro et considérer l’absence d’une base valide comme un motif de recalcul. Un bitmap d’allocation seul ne détecte pas la modification d’un bloc déjà alloué.
5. Envoyer les blocs et un manifeste versionné à un récepteur indépendant. Des adaptateurs côté destination assureront la conversion de format et la préparation du démarrage selon l’hyperviseur. La bascule exigera un dernier delta et une stratégie qui empêche les écritures concurrentes sur la source et la cible. Mesurer la durée de cette phase avant tout engagement de disponibilité.

Le premier jalon s’arrête à l’inventaire et aux contrats Go. Les prochains composants restent à implémenter et à qualifier sur les quatre versions de Windows Server. [Cycle de sauvegarde VSS](https://learn.microsoft.com/en-us/windows/win32/vss/overview-of-processing-a-backup-under-vss)

## Choix du langage

Go convient à la CLI, à l’orchestration, aux transferts et aux tests. Le débit dépendra en premier lieu du stockage, des tailles de blocs et du réseau. Rust mérite une évaluation ciblée si une couche native complexe ou un pilote devient nécessaire. Les interfaces VSS et de lecture isolent ces composants du reste de l’agent.
