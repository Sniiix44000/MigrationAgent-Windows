# État de reprise

## CBT et MFT

- CBT ETW désactivé dans le contrôleur, non qualifié. Les interruptions et redémarrages ont été rejetés. Le scan intégral reste obligatoire.
- Sur la paire RAW de 12 Gio, ETW seul couvre 16/28 blocs, ETW avec bitmap NTFS 28/28. Le MFT filtré couvre 28/28 avec 0 faux positif après lecture de 360 Mio par image. Le flux de l’enregistrement 52 expliquait 320 des 332 faux positifs initiaux. [Preuves](../MigrationCBTCompare-Filtered-RekEtxqe/mft.json) · [Attribution](../MigrationCBTCompare-Filtered-RekEtxqe/record-52.json) · [Comparaison initiale](../MigrationCBTCompare-Integrated-8SSqQ14i/full-scan.json)
- Nouvelle paire `ntfs-matrix` sur `WIN-CFUUIJPVB7O`, réalisée sur un VHDX de laboratoire GPT/NTFS de **2 Gio** (secteurs de 512 octets) avec sortie sur `G:`. La charge a exécuté troncature, suppression, extension, libération sparse, écrasement compressé et création puis renommage résident. La trace est arrêtée, les identifiants VSS sont distincts et les deux SHA-256 concordent après transfert. Le VHDX a été détaché. [Précontrôle](../MigrationMFTMatrix-RwRm3xnX/direct-preflight.json) · [Collecte](../MigrationMFTMatrix-RwRm3xnX/direct-evidence.json) · [Empreintes](../MigrationMFTMatrix-RwRm3xnX/inputs-verification.txt)
- Sur cette nouvelle paire, le scan exhaustif a lu **2 Gio par image** et trouvé **15 blocs modifiés** de 1 Mio. Le MFT filtré a relu 167 Mio par image et retenu **15 blocs sur 167 candidats initiaux**. Son audit intégral confirme **15/15 couverts, 0 omission, 0 faux positif**. La comparaison ETW seule du collecteur a trouvé 11/15 et relevé 4 omissions après les deux captures. Le CBT ETW reste désactivé dans le contrôleur. [Scan exhaustif](../MigrationMFTMatrix-RwRm3xnX/full-scan.json) · [MFT](../MigrationMFTMatrix-RwRm3xnX/mft.json) · [ETW seul](../MigrationMFTMatrix-RwRm3xnX/direct-etw.json)
- **Campagne `ntfs-matrix` sur F: (12 Gio, 30 décembre 2026).** Sur `pve01`, la MAC `BC:24:11:2A:98:FB` correspond à la VM 122 `WIN2025` (`WIN-CFUUIJPVB7O`). Le disque de sortie de 32 Gio `F-SSD02:vm-122-disk-4` (`scsi3`) a été ajouté à chaud et formaté en NTFS sous `T:`. Les deux images GPT de 12 Gio (secteurs de 512 octets) sont conservées sous `T:\MigrationMFTMatrix12\output\etw-vss-disk-44cb7ee31cc74187a38c908c4b01289e`. Les clichés VSS sont distincts, les six opérations ont abouti et la trace est arrêtée. La comparaison ETW du collecteur a échoué après les captures. Le CBT ETW du contrôleur reste désactivé.
- Le scan intégral indépendant a lu 12 Gio par image en 137,292 s et trouvé **21 blocs modifiés de 1 Mio**. Le MFT filtré a relu 354 Mio par image et retenu **21 blocs sur 354 candidats initiaux**. Ses offsets correspondent exactement à ceux du delta du scan intégral, avec **0 omission et 0 faux positif**. Les empreintes de base et finale du delta concordent avec celles des RAW. [Collecte](../MigrationMFTMatrix12-VnquOvbN/capture-evidence.json) · [Scan intégral](../MigrationMFTMatrix12-VnquOvbN/full-scan.json) · [MFT](../MigrationMFTMatrix12-VnquOvbN/mft.json) · [Vérification](../MigrationMFTMatrix12-VnquOvbN/verification.json)
- **Autres scénarios NTFS sur F: (12 Gio).** Le disque de sortie GPT/NTFS de 56 Gio `F-SSD02:vm-122-disk-5` (`scsi4`, `U:`) héberge les nouveaux essais et la paire matrice reste sur `T:`. Le premier lancement `ntfs-reuse` s’est arrêté avant capture car `etw-lab-reuse.ps1` manquait dans le paquet Windows. Le script du dépôt a été déployé et la campagne a été relancée dans `U:\MigrationMFTNTFS12-Retry`, avec `overwrite` enchaîné après `ntfs-reuse`. CBT ETW désactivé dans le contrôleur.

## Migration sur F-SSD02

- Précopie LVM-thin intégrée au contrôleur. Bascule SQLite réussie en 167 102 ms avec vérification avant démarrage. Comparaison intégrale indépendante réussie. [Preuves](../MigrationSystemBank-6gjkYVLJ/thin-refresh-dashboard.json) · [Comparaison](../MigrationSystemBank-6gjkYVLJ/thin-refresh-proof-summary.log)
- Retour arrière validé sur le banc, coupure SQLite de 123 942 ms. [Preuves](../MigrationSystemBank-6gjkYVLJ/thin-rollback-UcMxP4-dashboard.json)
- Source 128, cible 143 et son instantané préservés, ainsi que 146 et 147. Onze anciennes VM et leurs disques attachés ont été supprimés. [Contrôle](../MigrationSystemBank-6gjkYVLJ/proxmox-cleanup-verification.log)
- Le clone de secours isolé `migration-mft-matrix` (VM 132 sur `F-SSD02`), préparé pendant les vérifications d’accès, est arrêté. La charge `ntfs-matrix` a été exécutée sur le banc Windows d’origine.

## Outils

- MCP `migration-lab` en lecture seule, statut des jobs et inventaire F-SSD02. Réponses comparées aux commandes directes. Configuration dans [la documentation](docs/system-disk.md#mcp-de-consultation-du-banc).

## Prochaines actions

- Répéter la comparaison MFT sur les autres scénarios NTFS pris en charge avant toute qualification dans le contrôleur.
- Qualifier une application métier réelle et mesurer la coupure sur ce profil.

## Historique

[Résultats détaillés et anciennes procédures](STATUS-HISTORIQUE.md) · [Plan](PLANS.md) · [Objectifs](GOALS.md)
