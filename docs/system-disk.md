# Reconstruire un disque système Windows GPT/UEFI

Le prototype assemble hors ligne une image disque RAW à partir d’un modèle du disque et d’une image plus récente de sa partition Windows. Il conserve la taille du disque, les identifiants GPT, la partition EFI et les autres partitions du modèle, y compris MSR et Recovery lorsqu’elles existent. La reconstruction vérifie les deux tables GPT, la géométrie de la partition remplacée et le numéro de série NTFS. [Disposition UEFI/GPT Windows](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/configure-uefigpt-based-hard-drive-partitions?view=windows-11)

Le modèle doit être un disque GPT arrêté ou une image hors ligne cohérente. La partition de remplacement doit venir du **même volume NTFS**, avec les mêmes taille et géométrie. Le chemin actuel de capture VSS continue d’exclure le volume système. Les modes BIOS/MBR, le démarrage sécurisé et les volumes chiffrés exigent une qualification distincte.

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

Pour le cycle suivant, la source et la cible doivent utiliser la même génération confirmée. Le prototype lit et produit un nouveau fichier disque pour chaque application de delta. L’orchestrateur devra conserver les générations sur les deux côtés et choisir une mise à jour côté cible qui limite les réécritures pendant la bascule. [Transfert des fichiers et reprise réseau](network-transfer.md)

## Vérifier le démarrage sous Proxmox

1. Créer une VM de **laboratoire** à l’arrêt, sans interface réseau, avec un firmware OVMF et un disque de variables EFI.
2. Importer `systeme-reconstruit.raw` comme nouveau disque et le placer en premier dans l’ordre de démarrage. Utiliser SATA pour le premier essai avec le pilote Windows fourni. [VM QEMU/KVM dans Proxmox VE](https://pve.proxmox.com/pve-docs/chapter-qm.html)
3. Démarrer la VM et vérifier que la console atteint la configuration initiale ou l’ouverture de session Windows. Si la console reste dans OVMF, contrôler la présence de `\EFI\BOOT\BOOTX64.EFI` dans la partition EFI et réparer l’amorçage sur la **copie** avec BCDBoot depuis un environnement Windows de récupération. [Options BCDBoot](https://learn.microsoft.com/en-us/windows-hardware/manufacture/desktop/bcdboot-command-line-options-techref-di?view=windows-11)
4. Lors d’un futur essai avec applications en service, mesurer séparément l’arrêt des écritures, la capture finale, la recherche du delta, son transfert, son application, le démarrage et la première transaction réussie. Un test d’amorçage isolé ne mesure pas le temps d’interruption de la migration.

[Architecture de migration](architecture.md) · [Transfert réseau](network-transfer.md)
