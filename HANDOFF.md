# Relais technique

**Objectif** — Valider le démarrage UEFI d’un disque Windows reconstruit à partir d’une base GPT complète et d’un delta NTFS. À terme, répéter les deltas jusqu’au cutover. Évaluer un pilote seulement si les mesures le justifient.

**Fichiers** — `cmd/migrationagent/{main,systemdisk}.go`, `internal/systemdisk/{gpt,image,gpt_test}.go`, `README.md`, `docs/{architecture,system-disk}.md`. Modifications locales.

**Tests** — Tests Go, `go vet` et builds Windows/Linux OK. MBR protecteur Microsoft corrigé et GPT réelle validée.

**Étape 1 terminée** — Delta NTFS appliqué, `rebuild.ok` présent et journal vérifié. `layout.json` et `rebuilt-layout.json` sont identiques. Disque importé sur la VM de laboratoire en `sata0`, avec `boot: order=sata0`.

**Étape 2 en cours** — Démarrage UEFI validé avec le profil CPU `x86-64-v2-AES`. La VM isolée est allumée à l’écran de première configuration du VHDX d’évaluation Windows Server 2025.

**Prochaines actions**

1. Vérifier `migration-agent-lab.txt` sur le disque importé, arrêter la VM et consigner le résultat.
2. Répéter l’essai avec un serveur déjà configuré. Vérifier l’écran de connexion, les réglages et les services, puis mesurer les cycles de synchronisation à chaud jusqu’à la bascule.
3. Implémenter l’application directe des deltas sur un clone LVM-thin, puis valider le clone avant promotion. Ce parcours est décrit dans `docs/architecture.md`.
