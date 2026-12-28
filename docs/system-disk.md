# Reconstruire un disque système Windows GPT/UEFI

Le prototype assemble hors ligne une image disque RAW à partir d’un modèle du disque et d’une image plus récente de sa partition Windows. Il conserve la taille du disque, les identifiants GPT, la partition EFI et les autres partitions du modèle, y compris MSR et Recovery lorsqu’elles existent. La reconstruction vérifie les deux tables GPT, la géométrie de la partition remplacée et le numéro de série NTFS. [Disposition UEFI/GPT Windows](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/configure-uefigpt-based-hard-drive-partitions?view=windows-11)

Pour les commandes hors ligne de cette page, le modèle doit être une image GPT cohérente. La partition de remplacement doit venir du **même volume NTFS**, avec les mêmes taille et géométrie. La [capture à chaud depuis Windows](#capture-à-chaud-depuis-windows) produit une base utilisable par ces commandes. Les modes BIOS/MBR, le démarrage sécurisé et les volumes chiffrés exigent une qualification distincte.

## Préparer les fichiers

Si le modèle est au format VHDX, convertir une copie hors ligne en RAW avec QEMU. Prévoir l’espace pour le modèle, le volume et le disque reconstruit. L’assemblage conserve les régions GPT et les partitions. Il remet à zéro l’espace entre les partitions et laisse les blocs nuls sous forme de trous sur les systèmes de fichiers qui les prennent en charge.

```bash
qemu-img convert -f vhdx -O raw -S 4k modele.vhdx modele.raw
./migrationagent-linux gpt-info -disk modele.raw -sector-size 512
```

Identifier le numéro GPT de la partition Windows sur ce disque. Pour un test à blanc, l’extraire du modèle lui-même, puis l’utiliser comme remplacement. L’exemple suppose une partition Windows numéro 3 et des secteurs logiques de 512 octets. Consulter `gpt-info` pour choisir le numéro et vérifier la géométrie.

```bash
./migrationagent-linux gpt-extract -disk modele.raw -sector-size 512 -partition 3 -output windows.raw
./migrationagent-linux gpt-assemble -disk modele.raw -sector-size 512 -partition 3 -volume windows.raw -output systeme-reconstruit.raw
./migrationagent-linux gpt-info -disk systeme-reconstruit.raw -sector-size 512
```

Les commandes lisent les fichiers d’entrée en lecture seule et publient le résultat dans un nouveau fichier. Pour répéter un essai avec les mêmes noms, utiliser un nouveau répertoire de travail.

## Une copie initiale, puis les deltas

Envoyer le **disque RAW entier une seule fois** vers le récepteur pour établir la base GPT. Pour un cycle suivant, nommer la nouvelle capture de la partition Windows `windows-cycle-2.raw`. Calculer et envoyer uniquement le fichier delta qui correspond à cette partition.

```bash
./migrationagent-linux gpt-delta -disk modele.raw -sector-size 512 -partition 3 -volume windows-cycle-2.raw -output windows-cycle-2.delta
```

Sur la cible, appliquer le delta au disque complet déjà reçu. Le lecteur vérifie la base et la partition reconstruite par SHA-256. Les autres partitions et les métadonnées d’amorçage sont reprises de la base.

```bash
./migrationagent-linux gpt-apply -disk modele.raw -sector-size 512 -partition 3 -delta windows-cycle-2.delta -output generation-2.raw
```

Pour le cycle suivant, la source et la cible doivent utiliser la même génération confirmée. `gpt-apply` produit un nouveau fichier disque à chaque application. Pour le chemin direct sur périphérique bloc, le laboratoire utilise un clone LVM-thin et contrôle la GPT sur ce périphérique avec `sgdisk -v`. [Générations sur LVM-thin](architecture.md#générations-sur-lvm-thin) · [Transfert des fichiers et reprise réseau](network-transfer.md)

## Contrôler la taille du cliché et l’empreinte attendue

Sous Windows, `migrationagent snapshot-info -snapshot <périphérique VSS>` interroge un cliché existant. Il indique la taille du périphérique, la géométrie NTFS et si le dernier secteur est identique au secteur d’amorçage principal. Une mesure du volume monté ne détermine pas la longueur lisible du cliché. [Contrôleur Web](controller-web.md#capture-vss-et-transfert-du-delta-windows)

Pour un candidat LVM, `gpt-apply-direct -expected-sha256 <empreinte>` exige que l’image validée par le delta ait cette empreinte avant la première écriture. En mode `-check`, le rapport fournit `verifiedSha256` si tous les secteurs du candidat concordent déjà avec le résultat validé. `gpt-partition-hash` calcule la même empreinte à partir d’une partition d’un fichier RAW GPT, sans en extraire une copie.

Pour rejouer un delta depuis une référence donnée, ajouter `-expected-target-sha256 <empreinte-de-départ>`. Le contrôle mesure l’empreinte de la partition cible pendant la lecture préalable. Une empreinte différente renvoie le code 3 avant toute écriture.

## Répéter le delta final depuis Linux

Préparer la base RAW du disque entier pendant la précopie. Enregistrer son SHA-256 dans la génération vérifiée. Générer le manifeste pendant la précopie et conserver aussi le SHA-256 de ce manifeste dans les métadonnées de la génération.

```bash
./migrationagent gpt-block-manifest -base base.raw -base-sha256 "$BASE_SHA" -sector-size 512 -output base.blocks
```

Après retrait du trafic et arrêt propre de Windows, démarrer Linux depuis un média distinct. Identifier le disque source et ses secteurs logiques. Désactiver le montage automatique et présenter le disque entier en lecture seule au noyau. Pour une répétition sur images, remplacer `-source /dev/disk/by-id/…` par `-source-image final.raw`. Placer les sorties sur le stockage de travail.

```bash
./migrationagent gpt-delta-offline -source /dev/disk/by-id/… -sector-size 512 \
    -base-sha256 "$BASE_SHA" -manifest base.blocks -manifest-sha256 "$MANIFEST_SHA" -output final.delta
./migrationagent gpt-apply-offline -base base.raw -delta final.delta -sector-size 512 \
    -expected-sha256 "$FINAL_SHA" -output candidate.raw
```

La commande vérifie l’identité GPT et la géométrie de la source. Le delta couvre le disque entier, y compris les GPT, les partitions hors NTFS et les espaces entre partitions. Comparer le SHA-256 de `candidate.raw` à `finalSha256` du rapport source. Pour mesurer le chemin de référence ou si le manifeste est indisponible, passer `-base base.raw` à la place des deux options de manifeste. Comparer `baseBytesRead`, `currentBytesRead`, `scanMilliseconds` et `elapsedMilliseconds` dans les deux rapports.

Transférer le delta par le canal HTTPS existant et obtenir `FINAL_SHA` du rapport de la source par le canal de confiance du job. La commande `gpt-apply-offline` reconstruit un fichier candidat et vérifie les SHA-256 de la base et du résultat, l’identité du disque et les deux GPT avant publication. Son temps est rapporté séparément. Les commandes `gpt-apply` et `gpt-apply-direct` prennent des deltas de partition. Le raccordement de ce nouveau delta du disque entier au contrôleur et à l’adaptateur Proxmox reste à qualifier, ainsi que la lecture d’un périphérique réel après démarrage sous Linux.

## Historique — interface expérimentale CBT Windows

Cette procédure décrit l’interface et le banc du prototype `windows-storage-filter`; elle ne fait plus partie du plan d’implémentation actif. Le développement du pilote personnalisé est mis de côté. Pour la stratégie actuelle sans pilote supplémentaire, suivre [R&D — Migration Windows P2V/V2V](windows-p2v-rd.md), qui étudie VSS + ETW et impose une comparaison exhaustive des snapshots avant toute activation.

La VM de laboratoire représente un serveur physique. Côté source, effectuer toutes les opérations depuis Windows puis depuis le média Linux de secours. Réserver un disque de test dédié pour les écritures de qualification. L’hyperviseur héberge la VM et fournit sa console. Il peut aussi présenter le média de démarrage.

Le consommateur Go accepte un rapport expérimental `windows-storage-filter` avec le GUID GPT sous forme des 16 octets bruts de l’en-tête encodés en hexadécimal, la taille et les secteurs logiques du disque, le SHA-256 de la base et des pages contiguës couvrant le disque. Chaque page décrit ses plages modifiées. Le champ `windows` contient `baseCheckpoint`, `finalCheckpoint`, `continuous` et `cleanShutdown`. Le banc `rust-cbt-lab` compare une carte candidate aux différences de deux images temporaires, vérifie les omissions et peut émettre ce format avec `emit-map`. Le générateur écrit les pages en flux et refuse les cartes supérieures à la limite Go de 64 Mio. Il ne communique pas encore avec un pilote : les candidats et les assertions de continuité lui sont fournis par l’appelant. Il reste à établir une voie de pilote Rust pour Windows, son scellement après arrêt et sa qualification sur disque dédié. Pour le premier essai, utiliser un point de référence couvrant les octets du disque entier et conserver les écritures qui chevauchent le point de capture. Une base assemblée via VSS exige une vérification de l’équivalence de chaque région avec l’état de référence du suivi. Le prototype C/KMDF existant reste une référence de comportement. [Filtre CBT de laboratoire](../drivers/windows-cbt/README.md)

Après arrêt propre de Windows, démarrer Linux depuis le média séparé et garder le disque en lecture seule. Exécuter d’abord `gpt-delta-offline` pour obtenir une empreinte finale indépendante. Puis comparer la carte du filtre à cette empreinte et contrôler le candidat côté réception.

```bash
./migrationagent gpt-delta-cbt -base base.raw -base-sha256 "$BASE_SHA" \
    -source /dev/disk/by-id/… -base-checkpoint "$BASE_CHECKPOINT" \
    -final-checkpoint "$FINAL_CHECKPOINT" -cbt-map final.cbt.json \
    -cbt-map-sha256 "$MAP_SHA" -expected-source-sha256 "$FINAL_SHA" -output final.cbt.delta
./migrationagent gpt-apply-offline -base base.raw -delta final.cbt.delta \
    -expected-sha256 "$FINAL_SHA" -output candidate.raw
```

Ces exigences restent des critères de couverture pour toute carte candidate : écritures jusqu’à la fin de l’arrêt, opérations hors NTFS, zéros et commandes qui modifient le disque. Provoquer aussi pertes et interruptions; l’agent doit refuser la génération. Pendant la qualification, le SHA-256 indépendant nécessite un balayage intégral séparé. Le plan actif ne suppose plus qu’un filtre personnalisé fournira cette carte.

## Qualifier le CBT VMware

Utiliser deux snapshots du même disque VMware, avec CBT activé avant le premier point. Vérifier que la génération de base provient de l’export RAW du premier snapshot, puis consigner son SHA-256. Une base précopiée par VSS exige un contrôle d’égalité intégrale avec cet export avant de servir de référence CBT. Après l’arrêt propre de Windows, prendre le snapshot final et conserver la VM arrêtée. Identifier les snapshots par leur référence VMware et relever la clé du VMDK.

Depuis une session PowerCLI connectée au vCenter avec vérification TLS, exporter la carte du disque. Le script appelle `QueryChangedDiskAreas` jusqu’à la fin du disque et vérifie les références, la filiation des snapshots, l’UUID et la capacité du VMDK. Conserver le SHA-256 du JSON imprimé par le script via le canal de confiance du job.

```powershell
.\scripts\export-vmware-cbt.ps1 -Server $vcenter -VM VirtualMachine-vm-42 -BaseSnapshot snapshot-10 -FinalSnapshot snapshot-11 -DiskKey 2000 -BaseSHA256 $baseSha -Output .\final.cbt.json
```

Pour la qualification, exporter la vue logique exacte du snapshot final en RAW, ou l’exposer au Linux de secours en bloc et en lecture seule. Récupérer l’identifiant du snapshot depuis la procédure d’export du disque. Calculer son empreinte par un balayage indépendant, puis comparer le delta CBT à la reconstruction complète.

```bash
FINAL_SHA=$(sha256sum final.raw | cut -d ' ' -f 1)
./migrationagent gpt-delta-cbt -base base.raw -base-sha256 "$BASE_SHA" \
    -source-image final.raw -final-snapshot snapshot-11 \
    -cbt-map final.cbt.json -cbt-map-sha256 "$MAP_SHA" \
    -expected-source-sha256 "$FINAL_SHA" -output final.cbt.delta
./migrationagent gpt-apply-offline -base base.raw -delta final.cbt.delta \
    -expected-sha256 "$FINAL_SHA" -output candidate.raw
```

Le compteur `currentBytesRead` mesure les lectures source pendant le calcul du delta. Le contrôle GPT préalable est effectué séparément. Le moteur arrondit les plages aux blocs de réplication de 1 Mio, relit toute la base et calcule le SHA-256 du disque reconstruit. Ne mesurer le gain de la lecture sélective qu’après qualification sur des modifications de données, des écritures de zéros et des changements hors NTFS. Une fois le chemin qualifié, sa fiabilité dépend de la continuité CBT et de la correspondance exacte des vues. Si la carte est indisponible, incomplète ou incompatible, revenir à `gpt-delta-offline`, ou arrêter la bascule si la fenêtre ne permet pas le balayage.

## Mesurer le balayage de référence du CBT

Depuis PowerShell élevé, réserver un petit volume de données NTFS au laboratoire, par exemple un VHD monté sous `X:`. Choisir un répertoire de sortie existant sur un autre disque local et prévoir au moins quatre fois la taille de la partition. Compiler l’agent à partir de la révision qui expose les compteurs de lecture.

```powershell
go build -o .\bin\migrationagent.exe .\cmd\migrationagent
.\scripts\measure-cbt-baseline.ps1 -Agent .\bin\migrationagent.exe -LabDrive X -OutputDirectory C:\lab\cbt
```

Le scénario capture une base et une image courante via VSS après plusieurs mutations applicatives: écrasement de 4 Mio, extension de 1 Mio, troncature, suppression, changement d’horodatage, écriture dans un fichier clairsemé et dans un fichier NTFS compressé. Le point de contrôle USN est pris après préparation des témoins puis relu après les mutations. Le script tente d’associer les File IDs V2 actifs aux extents NTFS, arrondit les extents aux blocs de 1 Mio et compare ces candidats à la différence vraie calculée par lecture complète des deux RAW. Les suppressions, références impossibles à résoudre et enregistrements USN V3/V4 non pris en charge restent visibles dans `report.json`; ils rendent explicitement la qualification incomplète et font échouer le script après l’écriture du rapport. Une correspondance n’est acceptée que si toutes les références sont résolues et qu’aucun bloc modifié n’est manqué. Le delta complet reste la référence et la reconstruction est vérifiée par SHA-256. Une troisième capture sans mutation applicative mesure les changements d’arrière-plan de NTFS/VSS, avec un delta vérifié contre une comparaison RAW intégrale. Le rapport conserve les scénarios, les erreurs, les blocs candidats/manqués et les compteurs de lecture. L’essai lit plusieurs fois les images complètes; le temps n’est donc pas une mesure du futur gain CBT. Un résultat favorable ne suffit pas à faire des offsets USN/extents une source de production: la continuité du journal, l’identité du volume et la couverture des écritures hors fichiers restent à démontrer.

`scanMilliseconds` mesure le balayage à partir des deux images RAW, avec le calcul des empreintes, la comparaison, la compression et l’écriture des blocs modifiés. Les captures VSS et la reconstruction sont réalisées séparément. Les deux RAW servent de référence pour vérifier la couverture d’un futur suivi des écritures, notamment les plages remises à zéro.

## Vérifier le démarrage sous Proxmox

1. Créer une VM de **laboratoire** à l’arrêt, sans interface réseau, avec un firmware OVMF et un disque de variables EFI.
2. Importer `systeme-reconstruit.raw` comme nouveau disque et le placer en premier dans l’ordre de démarrage. Utiliser SATA pour le premier essai avec le pilote Windows fourni. [VM QEMU/KVM dans Proxmox VE](https://pve.proxmox.com/pve-docs/chapter-qm.html)
3. Démarrer la VM et vérifier que la console atteint la configuration initiale ou l’ouverture de session Windows. Si la console reste dans OVMF, contrôler la présence de `\EFI\BOOT\BOOTX64.EFI` dans la partition EFI et réparer l’amorçage sur la **copie** avec BCDBoot depuis un environnement Windows de récupération. [Options BCDBoot](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/bcdboot-command-line-options-techref-di?view=windows-11)
4. Lors d’un futur essai avec applications en service, mesurer séparément l’arrêt des écritures, la capture finale, la recherche du delta, son transfert, son application, le démarrage et la première transaction réussie. Un test d’amorçage isolé ne mesure pas le temps d’interruption de la migration.

## Résultats du laboratoire système

| Essai | Résultat |
| --- | --- |
| Copie initiale | Disque GPT de 80 Gio vérifié par SHA-256. La réplique a atteint le bureau Windows en réseau isolé. |
| Delta à chaud sur clone RAW | 32 595 blocs différents sur 80 902 comparés. 7,90 Go compressés transférés. Empreinte de la plage VSS, GPT et fichier témoin vérifiés. |
| Démarrage depuis un clone LVM-thin | Disque de référence identique à l’image RAW vérifiée. Un clone isolé a atteint l’écran de verrouillage Windows. |
| Commande Go sur LVM classique et LVM-thin | Même disque GPT synthétique de 64 Mio sur les deux volumes. Le contrôle annonce 1 536 octets à écrire et l’application écrit exactement ce volume. Après simulation d’une interruption par écriture préalable d’un secteur, la reprise écrit les 1 024 octets restants. Une relance écrit zéro octet. Le contenu intégral des deux disques correspond au résultat attendu. |
| Commande Go sur une image Windows de 64 Gio | Sur F-LOCAL en LVM-thin, copie initiale en 4 min 7 s et contrôle en lecture seule en 16 min 55 s. Le delta MAWDLT01 de 72 352 376 octets a entraîné 67 109 376 octets d’écritures. Application en 33 min 49 s, dont 16 min 30 s de contrôle, 11 min 52 s pour la passe d’écriture et 5 min 27 s pour la vérification. SHA-256 NTFS et GPT validés. Le groupe de volumes disposait de 45,77 Gio libres en LVM classique, ce qui a limité ce test Windows au LVM-thin. |
| Commande Go avec préparation des secteurs | Sur F-LOCAL en LVM-thin, application du même delta à la même image en 17 min 26 s, soit 48 % de moins. Contrôle préalable en 11 min 58 s, écriture en 56 ms, synchronisation en 363 ms et vérification en 5 min 28 s. Les 67 109 376 octets écrits, le SHA-256 NTFS et la GPT ont été vérifiés. La copie initiale a pris 3 min 33 s et le volume temporaire a été supprimé. |
| Démarrage de l’image Windows après le delta Go | La VM 128, sans interface réseau, a atteint l’écran de configuration initiale de Windows. Cet écran était visible lors du contrôle de la console 3 min 46 s après la demande de démarrage. |
| Delta direct repris sur LVM-thin | 36 673 blocs corrigés sur 80 804 comparés. 16,96 Go compressés pour 38,45 Go bruts. SHA-256 NTFS, GPT et fichier témoin vérifiés. Démarrage isolé jusqu’à l’écran de verrouillage Windows. |

Après le redimensionnement de `C:` et de WinRE, le script de laboratoire a vérifié l’offset et la nouvelle taille de `C:`, la limite de lecture du cliché et la présence du secteur d’amorçage NTFS de secours. La validation du prochain démarrage dépend de l’achèvement du delta, du contrôle des régions hors VSS et de la vérification des deux GPT. La qualification des applications et la durée de la bascule restent à mesurer.

[Architecture de migration](architecture.md) · [Transfert réseau](network-transfer.md)
## Capture à chaud depuis Windows

**Développé · À qualifier sur W10-REBOND.** La commande `capture-system` est incluse dans le paquet Windows 0.0.2. La création d’une base et d’un delta avec ce paquet, suivie du transfert et du démarrage de la cible isolée, reste à vérifier sur la VM 106. [Point de reprise de la qualification](../HANDOFF.md#reprendre-la-qualification-de-w10-rebond)

Exécuter l’agent en administrateur, dans un dossier de travail existant sur un autre disque local. Prévoir assez d’espace pour la taille annoncée du disque source. La commande prend en charge un disque GPT avec une partition Windows NTFS déchiffrée, une partition EFI et, le cas échéant, des partitions MSR ou de récupération. Elle lit la partition Windows depuis VSS et les autres partitions depuis le disque source. Éviter toute opération de partitionnement et toute mise à jour de l’amorçage ou de la récupération pendant la capture.

```powershell
migrationagent.exe capture-system -output E:\Migration\system-base.raw
Get-FileHash E:\Migration\system-base.raw -Algorithm SHA256
migrationagent.exe capture-system -base E:\Migration\system-base.raw -output E:\Migration\system.delta
```

Le rapport JSON indique la taille du disque et du cliché, la taille de secteur et le numéro GPT de la partition Windows. Vérifier la base avec `gpt-info` et relever l’empreinte de la partition avec `gpt-partition-hash` en utilisant ce numéro. La base doit rester intacte pour la génération et l’application du delta. Si les GPT ou les données hors de la partition Windows ont changé, capturer une nouvelle base. Réutiliser `gpt-apply` ou `gpt-apply-direct` sur une cible arrêtée. La capture historique de volumes de données reste accessible via `capture`.

### Mesures de référence sur W10-REBOND

Le 28 novembre 2026, l’agent 0.0.2 a capturé à chaud Windows 10 Entreprise x64, build 19045, en GPT/UEFI. Le disque source était le disque 0. L’agent a écrit la base RAW sur le disque 1, qui hébergeait E: en NTFS. Les heures sont celles de Paris.

| Mesure | Valeur relevée |
| --- | --- |
| Taille de la base RAW | 77 309 411 328 octets (72 Gio) |
| Taille de secteur logique | 512 octets |
| Taille de la partition GPT 4 et du cliché VSS | 76 714 515 456 octets |
| Espace libre sur E: avant la capture | 93 894 201 344 octets (87,4 Gio) |
| Temps écoulé entre le lancement de `capture-system` à 20 h 13 min 58 s et son rapport à 21 h 04 min 16 s | 50 min 18 s |
| Débit moyen rapporté à la taille de l’image logique | 24,4 Mio/s |
| Vérification GPT des deux tables | Réussie |
| Secteur d’amorçage NTFS de secours dans le cliché | Identique au secteur principal |
| SHA-256 de la partition 4 dans la base | `5e80e7f58c3cee76d71eba3c17a15364dda67ba0f9138a17bbc88a57b171255d` |

Le débit couvre la capture jusqu’à la publication de la base locale. À la clôture du relevé, le SHA-256 du disque entier n’était pas disponible et la tâche de delta avait atteint son délai d’attente. [Reprise de la qualification](../HANDOFF.md#reprendre-la-qualification-de-w10-rebond)

### Précopie par le contrôleur sur images RAW

Sur Linux avec Python 3.11 ou supérieur, installer `offline-disk-hook.py` et
placer sa configuration `offline-disk-hook.json` à côté de l’exécutable. Pour
un contrôleur dédié à ces essais, associer le chemin absolu du hook aux phases
`preflight`, `capture`, `transfer`, `apply` et `verify` dans le fichier de
configuration passé à `migrationcontroller -hooks`. Définir les réglages
suivants pour chaque cible fichier.

| Champ | Valeur |
| --- | --- |
| `agent` | Chemin absolu vers le binaire Linux `migrationagent`. |
| `targets` | Objet indexé par la valeur de `target` de la migration. |
| `source`, `storage` | Valeurs correspondantes de la migration, dans l’entrée cible. |
| `baseImage`, `baseSHA256` | Image RAW GPT de départ et empreinte indépendante. |
| `sourceImage`, `sourceSHA256` | Image RAW GPT finale stable et empreinte indépendante. |
| `sectorSize` | Taille de secteur logique, 512 ou 4 096 octets. |
| `work`, `destination` | Répertoires absolus distincts, accessibles au hook et réservés à ses artefacts. |

Le hook appelle `gpt-delta-offline` avec les deux images complètes, copie le delta
dans le répertoire cible du job et appelle `gpt-apply-offline` pour créer
`candidate.raw`. La phase de vérification relit le candidat et compare son
SHA-256 avant la publication de la génération par le contrôleur. Toute précopie
suivante utilise le candidat de la génération précédemment validée comme base.
Prévoir l’espace nécessaire au candidat complet et aux deltas dans les deux
répertoires. Le profil de cette procédure est une cible fichier avec des images
stables. L’écriture vers un volume Proxmox et la bascule avec démarrage restent
à raccorder et à qualifier pour ce parcours disque entier.
