# État de reprise

## CBT et MFT

- **CBT ETW désactivé et non qualifié.** Les contrôles rejettent les collectes interrompues et les reprises après redémarrage. Le MFT sert à la validation dans les parcours RAW et LVM-thin. Le scan intégral reste obligatoire.
- **Captures RAW du banc rejouées hors ligne.** Sur les trois paires de 12 Gio conservées sur T: et U:, le MFT couvre 21/21 blocs pour `ntfs-matrix`, 27/27 pour `ntfs-reuse` et 10/10 pour `overwrite`. En synthétique, il peut manquer des écritures à taille constante, dans des flux nommés ou hors partition.
- **Régressions locales.** Lancer `./scripts/test-mft-omissions.sh <journal.json>`. Les douze cas passent, ainsi que `go test ./... -count=1` et `go vet ./...`. Le cas 4 Kio exige `sfdisk --sector-size`. Aucun essai sur le banc pour ce rejeu.

| Cas synthétique GPT/NTFS 4 Kio | Résultat MFT face au scan intégral |
| --- | --- |
| Écrasement résident | 1/1 bloc |
| Écrasement non résident à taille constante | 0/3 blocs |
| Extension non résidente de 4 à 5 Mio | 4/4 blocs |
| Troncature non résidente de 4 à 2 Mio | 2/2 blocs |
| Séquence de mise à jour MFT corrompue | `unavailable` |

- **Dernier essai, troncature non résidente sur GPT/NTFS 4 Kio.** Le cas `nonresident-truncation-4k` remplace via `ntfscp` le contenu de 4 Mio par son préfixe de 2 Mio. Le MFT couvre les **2 blocs de 1 Mio** détectés par le scan intégral, avec **0 omission et 0 faux positif**. Le contrôleur publie `matched`, la génération provient de `full_scan` et `cmp` confirme l’égalité avec l’image finale. Les douze cas du script local passent. [Journal JSON](../MigrationMFTLocalCI-3NZkBa/mft-test.json)

[Détails des campagnes et preuves MFT](STATUS-HISTORIQUE.md#campagnes-cbt-et-mft)

## Migration sur F-SSD02

- **Pilote SQLite (30 décembre 2026).** Une bascule isolée de la source 128 vers la cible 127 sur F-SSD02 a réussi avec le CBT ETW désactivé. Coupure mesurée entre les confirmations du dernier commit sur la source et du premier sur la cible : **125,198 s**, pour un budget de 300 s. La vérification avant démarrage a pris **23,177 s**. La transaction cible a confirmé la présence de la ligne source. Après une réponse perdue de l’agent invité avant clôture de la source, le même job a repris avec un nouvel identifiant de transaction, en conservant la précopie et la répétition déjà validées. La source et la VM de répétition 129 sont arrêtées, la cible tourne sans interface réseau et l’instantané de preuve est conservé. [Mesure](../MigrationSQLitePilot-CnTRJNxn/resume.log) · [Contrôleur](../MigrationSQLitePilot-CnTRJNxn/dashboard.json) · [État final](../MigrationSQLitePilot-CnTRJNxn/final-state.log)
- Précopie LVM-thin intégrée au contrôleur. Bascule SQLite réussie en 167 102 ms avec vérification avant démarrage. Comparaison intégrale indépendante réussie. [Preuves](../MigrationSystemBank-6gjkYVLJ/thin-refresh-dashboard.json) · [Comparaison](../MigrationSystemBank-6gjkYVLJ/thin-refresh-proof-summary.log)
- Retour arrière validé sur le banc, coupure SQLite de 123 942 ms. [Preuves](../MigrationSystemBank-6gjkYVLJ/thin-rollback-UcMxP4-dashboard.json)
- Source 128, cible 143 et son instantané préservés, ainsi que 146 et 147. Onze anciennes VM et leurs disques attachés ont été supprimés. [Contrôle](../MigrationSystemBank-6gjkYVLJ/proxmox-cleanup-verification.log)
- **Nettoyage F-SSD02 (30 décembre 2026).** Les VM 127, 129, 132, 135, 136 et 138, leurs 8 disques et les 2 instantanés LVM-thin de la VM 135 ont été supprimés. L’inventaire confirme leur absence et la présence des autres VM. Les 6 images RAW de 12 Gio sur `T:` et `U:` ont été retrouvées dans Windows et les rapports sont conservés. L’espace libre du pool est passé de 98,48 à 110,48 Gio, soit environ 12 Gio récupérés. [Inventaire](../MigrationBankCleanup-bocAyiwb/verification.log) · [Captures RAW](../MigrationBankCleanup-bocAyiwb/raw-verification.json)

## Outils

- MCP `migration-lab` en lecture seule, statut des jobs et inventaire F-SSD02. Réponses comparées aux commandes directes. Configuration dans [la documentation](docs/system-disk.md#mcp-de-consultation-du-banc).

## Prochaines actions

- Étendre la qualification MFT au-delà des trois scénarios du collecteur sur F: (matrice, réutilisation et écrasement), en gardant le scan intégral comme référence.
- Qualifier une application métier réelle et mesurer la coupure sur ce profil.

## Historique

[Résultats détaillés et anciennes procédures](STATUS-HISTORIQUE.md) · [Plan](PLANS.md) · [Objectifs](GOALS.md)
