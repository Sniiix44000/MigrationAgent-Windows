# Instructions du dépôt

MigrationAgent-Windows : agent Go de migration P2V/V2V Windows vers Proxmox, contrôleur Linux. Préserver l'intégrité, la reprise et la sécurité avant les gains de performance.

## Contexte à la demande
- Vérifier `git status --short --branch` avant tout travail. Préserver les changements de l'utilisateur.
- Pour reprendre un chantier, lire `STATUS.md` ; pour planifier, consulter `PLANS.md` et les critères de `GOALS.md` si nécessaire.
- Ne pas lire automatiquement tout le README, l'architecture ou les archives. Chercher avec `rg` puis limiter la lecture aux sections utiles. `HANDOFF.md` est un index historique, pas un état courant.
- Repères : inventaire/API → `docs/api.md` ; architecture et pilote → `docs/architecture.md` ; VSS/GPT/LVM-thin → `docs/system-disk.md` ; CBT/ETW → `docs/windows-p2v-rd.md` ; contrôleur/Web → `docs/controller-web.md` ; transfert → `docs/network-transfer.md` ; déploiement → `docs/installation-controleur.md`.
- Éviter les dumps complets, logs répétitifs et relectures inutiles ; rapporter les extraits et erreurs pertinents. Conserver les preuves originales hors du contexte actif.
- Privilégier un agent pour les tâches simples. Déléguer uniquement les travaux réellement indépendants et utiles ; éviter la duplication du contexte.

## Sécurité et qualification
- CBT ETW non qualifié : conserver `qualified=false`, `complete=false` et le scan intégral tant qu'une preuve indépendante de complétude et de continuité n'est pas établie.
- Bloquer les deltas si l'identité, la géométrie, le cliché ou la génération de base est incertaine ; préserver la génération vérifiée, confirmer les écritures durables et vérifier indépendamment le candidat.
- Aucun écrit brut, arrêt, bascule, installation distante ou nettoyage de ressources externes sans autorisation et vérification de la cible. Essais de panne uniquement sur le banc jetable isolé ; ne jamais supprimer des clichés VSS étrangers. Avant démarrage cible, confirmer l'arrêt ou le blocage de la source selon le protocole ; jamais de double écriture de production.
- Ne pas exposer secrets, jetons ou contenu des disques dans les sorties. Distinguer preuves synthétiques, essais sur disque de données et qualification réelle du disque système.

## Tests et continuité
- Exécuter les tests ciblés pour les changements de code ; `go test ./...` et `go vet ./...` pour les changements transverses ou avant livraison. Tests Windows/PowerShell selon les composants touchés ; une compilation croisée ne vaut pas exécution native. Les tests de laboratoire réels sont distincts et nécessitent autorisation.
- Pour un changement critique VSS/CBT/ETW, GPT ou bascule, privilégier un raisonnement élevé et vérifier les invariants. Ne pas sacrifier l'intégrité pour économiser des tokens.
- Après un résultat significatif, actualiser `STATUS.md` en remplaçant l'état obsolète (objectif : 1 000 tokens). Indiquer date, révision, résultat, limites, preuve et prochaine action. Déplacer les détails anciens dans `docs/archive/` en conservant les liens. Ne pas répliquer le même contenu dans plusieurs fichiers.
