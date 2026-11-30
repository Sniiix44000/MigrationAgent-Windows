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

## Mesurer le balayage de référence du CBT

Depuis PowerShell élevé, réserver un petit volume de données NTFS au laboratoire, par exemple un VHD monté sous `X:`. Choisir un répertoire de sortie existant sur un autre disque local et prévoir environ quatre fois la taille de la partition. Compiler l’agent à partir de la révision qui expose les compteurs de lecture.

```powershell
go build -o .\bin\migrationagent.exe .\cmd\migrationagent
.\scripts\measure-cbt-baseline.ps1 -Agent .\bin\migrationagent.exe -LabDrive X -OutputDirectory C:\lab\cbt
```

Le scénario capture deux images RAW via VSS. Après la première capture, `usn-checkpoint` enregistre l’identité du volume, celle du journal NTFS et son curseur. Entre les captures, le script réécrit le même fichier témoin de 4 Mio avec des zéros et synchronise l’écriture; il relit ensuite le journal depuis le curseur. La commande refuse d’avancer si l’identité du volume ou du journal change, ou si l’USN enregistré a été tronqué. Elle restitue les références de fichiers et les raisons USN pour mesurer l’observation des écritures. Elle ne déduit pas encore les offsets physiques: un numéro de fichier USN ne suffit pas à localiser sûrement des blocs, en particulier pour les fichiers supprimés, clairsemés, compressés et les métadonnées NTFS. Le delta complet reste la référence. Le script reconstruit la seconde image, compare les SHA-256 et soumet à `compare-cbt` les blocs trouvés en comparant intégralement les deux RAW. Chaque essai conserve les images, le delta, le point de contrôle et, après validation, un `report.json` avec les compteurs de balayage, le rapport USN et la comparaison.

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
