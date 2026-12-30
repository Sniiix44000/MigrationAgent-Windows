# Instructions de reprise Codex

Lire d’abord [SESSION-RESUME.md](../SESSION-RESUME.md), [GOALS.md](GOALS.md) et [PLANS.md](PLANS.md). Vérifier `git status --short --branch` avant toute modification. Préserver les changements déjà présents, y compris les fichiers non suivis.

## Économie de contexte

- Lire [STATUS.md](STATUS.md) uniquement jusqu’à `## Historique technique` exclue (environ les 170 premières lignes) ; ne jamais le lire en entier par défaut. Pour [l’historique technique](STATUS.md#historique-technique), chercher le titre utile avec `grep`, puis lire seulement la section ciblée (`read` avec `offset` et `limit`).
- Lire [README.md](README.md) et `docs/` par recherche ciblée, seulement pour la section nécessaire.
- Ne pas relire un fichier déjà consulté ; privilégier `grep`, `sed -n` et les extraits courts. Éviter les sorties longues et résumer les résultats.

## Carte du dépôt

- `cmd/migrationagent/` contient la CLI Windows et les commandes de capture et de qualification. `cmd/migrationcontroller/` démarre le contrôleur.
- `internal/` contient l’API, le contrôleur et son interface Web, l’inventaire, VSS, la réplication, le disque système et le transfert.
- `scripts/` contient les scripts de collecte, de qualification, d’installation et de raccordement. `tests/` contient les tests PowerShell, Python et JavaScript. Les tests Go résident à côté du code.
- `docs/` contient les procédures et les décisions techniques. `src/` documente des contrats et `rust-cbt-lab/` contient une piste expérimentale. [Architecture](docs/architecture.md)

## Vérifications

Avec Go 1.25, exécuter `go test ./...` et `go vet ./...` pour les changements Go. Sous Windows PowerShell 5.1, lancer `powershell.exe -NoProfile -NonInteractive -File .\tests\Inventory.Tests.ps1` pour l’inventaire. Sous Linux, les tests Go locaux ne remplacent pas les essais VSS et ETW sous Windows. [Tests et qualification](README.md#tests-et-qualification)

Pour un changement du hook de disque Proxmox, lancer `python3 -m unittest discover -s tests -p test_proxmox_disk_hook.py`. Pour une modification du tableau de bord, lancer les tests Node correspondants avec `node --test tests/*.test.cjs`. Consigner les commandes effectivement exécutées et leur environnement.

## Banc et preuve

- Utiliser les identifiants et emplacements de [STATUS.md](STATUS.md) pour retrouver les preuves. Garder les mots de passe et jetons hors du dépôt. Conserver les captures volumineuses dans le stockage du banc et référencer leurs identifiants et empreintes quand elles sont disponibles.
- Réserver les essais de panne et d’écriture brute aux supports de laboratoire prévus. Avant un essai, vérifier source, cible, géométrie, espace de sortie, accès et collectes actives. Obtenir l’autorisation explicite avant un redémarrage du banc.
- Préserver la validation d’identité et refuser la qualification si la continuité est incertaine. Maintenir le balayage intégral sur le parcours exact tant que la couverture des écritures reste à démontrer. [Protocole R&D](docs/windows-p2v-rd.md#plan-expérimental-et-portes-de-validation)
- Mettre à jour [STATUS.md](STATUS.md) lorsqu’un résultat, un blocage ou la prochaine action change. Consigner les décisions durables dans le document technique concerné et les reporter dans [GOALS.md](GOALS.md) si elles modifient le périmètre ou les critères du pilote.
