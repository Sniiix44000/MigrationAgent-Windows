# État de reprise

Point de reprise du 29 décembre 2026. La branche locale `main` part du commit `9ab8d82`, également observé sur `origin/main` lors de l’audit. Relire `git status --short --branch` avant tout travail.

## Rejeu de l’interruption du collecteur ETW

Le comparateur Go compilé sous Linux depuis l’arbre local a rejeté le fichier de preuve original de la sonde interrompue en phase `tracing`. Le rejeu utilise la carte de la campagne complète comme entrée de contrôle et deux chemins RAW absents. Code de sortie 1, preuve de collecte invalide, zéro octet lu sur les deux images et aucun delta produit. Le diagnostic indique que le collecteur n’a pas terminé les deux captures et l’arrêt de la trace. Le suivi ETW demeure `qualified=false` et `complete=false`. [Rapport du rejeu](../MigrationTrace-cc07ddedfd8f4074a9b45743be538f95/replay/rejection.json)

## Scan intégral de repli vérifié

Le 28 décembre 2026, sur la paire RAW de la campagne `MigrationETW-80cc4a3a48cf473d8ce98332e83d76cd` (disque de données F: GPT NTFS, 12 Gio, secteurs logiques de 512 octets), la commande Linux `gpt-delta-offline` a lu intégralement les deux images copiées via SMB. L’image finale du collecteur s’appelle `current.raw`. Le scan a détecté 28 blocs modifiés et produit un delta de 5 698 081 octets en 19,4 s, hors copie SMB. `gpt-apply-offline` a généré un candidat distinct en 17,5 s. `cmp` a confirmé l’égalité octet par octet sur les 12 Gio et les deux SHA-256 concordent. [Scan](../MigrationFallback-7srFmMud/scan.json) · [Application](../MigrationFallback-7srFmMud/apply.json) · [Vérification](../MigrationFallback-7srFmMud/verification.json)

Le repli est ainsi vérifié sur une paire d’images existante du banc. La sonde interrompue en phase `tracing` n’avait produit aucune image. Le suivi ETW conserve `qualified=false` et `complete=false`.

## Précopie disque entier via le contrôleur

Le 29 décembre 2026, l’API du contrôleur et son moteur ont exécuté les cinq phases de précopie via le nouvel adaptateur Linux, avec les images réelles du disque F: de 12 Gio et une cible RAW. Génération publiée après vérification sur disque. Le scan a lu 24 Gio et détecté 28 Mio de blocs modifiés. Le transfert a remis un delta de 5 698 081 octets dans le répertoire cible, puis le candidat a été reconstruit en entier. Le candidat correspond octet par octet à l’image finale et les deux empreintes SHA-256 concordent. Le suivi ETW est resté désactivé. [Empreintes](../MigrationControllerOffline-VDdThHdM/verification.sha256) · [Configuration de l’adaptateur](docs/system-disk.md#précopie-par-le-contrôleur-sur-images-raw) · [Journal du contrôleur](../MigrationControllerOffline-VDdThHdM/controller.log) · [État de la génération](../MigrationControllerOffline-VDdThHdM/dashboard.json)

## Import du candidat sur Proxmox F-SSD02

Le 29 décembre 2026, le candidat de précopie a été transféré sur `pve01` (192.168.1.160) via SSH, vérifié par SHA-256, puis importé sur `F-SSD02:vm-127-disk-0`. La VM de test 127 `migration-offline-f-test` est arrêtée, sans carte réseau et sans démarrage automatique. `cmp` a comparé les 12 Gio du volume LVM-thin au candidat RAW sur Proxmox. Le SHA-256 du volume correspond à celui de l’image finale du banc. Le contrôleur a produit le candidat fichier et l’import Proxmox a été exécuté ensuite via SSH. [Journal d’import](../MigrationControllerOffline-VDdThHdM/proxmox-import.log) · [Vérification du volume](../MigrationControllerOffline-VDdThHdM/proxmox-verification.log)

## Prochaine action

Raccorder l’import sur `F-SSD02` au contrôleur. Qualifier ensuite la bascule avec un disque système de test, une comparaison intégrale contre la source arrêtée et une preuve du démarrage de Windows sur une VM isolée. Garder le CBT ETW désactivé pendant l’essai. La VM 127 contient le disque de données F: du banc. [Plan de qualification](PLANS.md)

## Derniers résultats du 28 décembre 2026

Banc Windows Server 2025 à 192.168.3.32, disque de données F: GPT NTFS de 12 Gio, numéro 1, `drive-scsi1`.

- Le GUID de la notification initiale était `GUID_IO_VOLUME_MOUNT`. L'initialisation du handle avant abonnement et le contrôle après abonnement ont permis une observation sans notification.
- Comparaison complète `MigrationETW-80cc4a3a48cf473d8ce98332e83d76cd` réussie sur ce disque de laboratoire : 28/28 blocs couverts, 5 faux positifs, pertes ETW nulles, identité continue vérifiée sur l'intervalle. Preuves dans `../qualification-MigrationETW-80cc4a3a48cf473d8ce98332e83d76cd/` et son manifeste SHA-256.
- Interruption de l'observateur `MigrationIdentity-6571c9923a044b27af4ca56b3ea1bfd0` : arrêt normal réussi, interruption et expiration refusées avant lecture RAW, fichiers de preuve préservés au redémarrage du processus. Sonde ETW `MigrationTrace-cc07ddedfd8f4074a9b45743be538f95` : collecteur interrompu, session résiduelle arrêtée, aucune image créée.
- Binaire Windows amd64 utilisé pour la comparaison et les sondes, SHA-256 `5bf04425378b20aaeb44e9f048c01cd545f3b040facb043b4b4781549aa3024c`. Tests et vet Go réussis sous Linux, compilation Windows amd64 et arm64 et vet Windows amd64 réussis. Les tests Go Windows ont été compilés, sans exécution native.
- `qualified=false`, `complete=false`. Le scan intégral reste obligatoire. Au contrôle après cette comparaison, aucun agent, cliché VSS ni trace MigrationETW ne restait actif. Le redémarrage du banc a fait l’objet de l’essai décrit plus bas.
- **Validation locale**. Le relais du 28 décembre rapporte des comparaisons réussies sur images GPT synthétiques à secteurs de 512 et 4 096 octets, avec carte de blocs injectée. Le résumé local rapporte aussi le succès de `go test ./...` et `go vet ./...`. Ces résultats sont datés et leur correspondance avec toutes les modifications locales actuelles reste à vérifier. [Relais technique](HANDOFF.md#reprise-cbt-du-28-décembre-2026)

## Travail local en cours

Avant la création de cette documentation, le répertoire contenait 13 fichiers suivis modifiés et 5 fichiers non suivis.

| Chantier | Changements à préserver |
| --- | --- |
| CBT et documentation | Observation de l’identité du disque, collecte du GUID de l’action 6 et contrôle autour de l’abonnement. Script de vérification du banc, comparatif CBT et outil de comparaison hors ligne. |
| Contrôleur Web | Invalidation de la répétition précédente après une nouvelle précopie et ajustement de l’attente entre actualisations du tableau de bord, avec tests locaux associés. |
| Précopie disque entier | Hook Linux pour la cible RAW, diagnostic et documentation dans l’index. L’import sur le volume Proxmox a été réalisé séparément. |
| Raccordement Proxmox | Alignement du type de partition GPT attendu sur `basic-data`, avec ajustement du test Python. |

## Preuves et accès

- [Essai initial refusé en `identity-watch-failed`](../qualification-MigrationETW-709032c750ce452c802ea43f4d3ced89/sha256.json)
- [Manifeste de la comparaison réussie](../qualification-MigrationETW-80cc4a3a48cf473d8ce98332e83d76cd/sha256.json) et [rapport de comparaison](../qualification-MigrationETW-80cc4a3a48cf473d8ce98332e83d76cd/output/etw-vss-disk-8800817bfb754466b60869566fb1d705/etw-compare-f3cdd7b8df0c4cd888f38fedd3c1fa51/comparison.json)
- [État des essais d’interruption de l’observateur](../MigrationIdentity-6571c9923a044b27af4ca56b3ea1bfd0/etw-identity-interruption-c141158d8e7e40c4b829e9c56352169a/interruption-state.json) et [preuves de capture de la sonde ETW interrompue](../MigrationTrace-cc07ddedfd8f4074a9b45743be538f95/output/etw-vss-disk-158a275805584c708ed1be16ee527841/capture-evidence.json)

Les liens vers le dossier parent correspondent aux artefacts locaux. Depuis un nouveau clone, demander à l’opérateur du banc les dossiers identifiés dans ces liens.

## Continuité CBT après redémarrage de 192.168.3.32

Windows a redémarré le 28 décembre 2026 à 22:05:52 UTC. Les inventaires avant et après concordent pour le disque F: GPT NTFS de 12 Gio. Après le démarrage, aucun agent, cliché VSS ni session MigrationETW n'était actif. Un nouvel observateur s'est terminé sans notification.

Le rejeu local de la comparaison avec la trace ETW précédente et la preuve du nouvel observateur a retourné le code 1. L'intervalle de la nouvelle observation ne couvre pas l'ancienne trace. Le comparateur a rejeté le dossier avant lecture des images, avec zéro octet lu. La continuité à travers le redémarrage est refusée et le scan intégral est requis. Ce test a vérifié le rejet de la reprise CBT. Le scan intégral a ensuite été validé sur la paire RAW conservée du banc, comme décrit plus haut.

Preuves dans `../MigrationReboot-1dd4a428ec8148ab9a045f9ed1b02eaa/` et `../MigrationIdentity-d88dc178613d405d85be78bd0330f343/watch.json`. Le CBT demeure `qualified=false` et `complete=false`.
