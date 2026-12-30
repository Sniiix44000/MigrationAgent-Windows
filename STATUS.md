# État de reprise

Dernier état technique documenté : 29 décembre 2026. Vérifier la révision Git, l'état du dépôt et du banc avant de reprendre ; les observations ci-dessous sont historiques, non retestées lors de la réorganisation.

## État actuel
- Précopie disque entier via le contrôleur validée sur disque de données F: GPT/NTFS, 12 Gio, secteurs 512 octets. Scan de 24 Gio, 28 Mio de blocs modifiés, delta 5 698 081 octets ; candidat égal octet par octet à l'image finale (SHA-256 concordant).
- Import SSH séparé sur Proxmox F-SSD02, volume de la VM de test 127 : comparaison intégrale et SHA-256 concordants. VM observée arrêtée, sans réseau ni démarrage automatique. Ce n'est pas une qualification du disque système.
- CBT ETW : comparaison laboratoire 28/28 blocs couverts, 5 faux positifs, pertes nulles ; continuité refusée après interruption ou redémarrage. `qualified=false`, `complete=false` ; scan intégral obligatoire. Rejeu du collecteur interrompu refusé avant lecture RAW (code 1, zéro octet).
- Repli intégral validé sur la paire RAW F: : 28 blocs, scan 19,4 s hors SMB ; application 17,5 s ; égalité intégrale vérifiée.
- Derniers tests rapportés : Go test/vet Linux, compilation Windows amd64/arm64 et vet Windows amd64 ; tests Windows compilés mais non exécutés nativement. Les changements locaux recensés à la date du relais et la correspondance avec le code courant doivent être revérifiés.

## Prochaine action
Intégrer l'import F-SSD02 au contrôleur ; qualifier interruptions avant/après écriture durable et confirmation. Puis tester une bascule sur disque système de laboratoire : comparaison intégrale avec source arrêtée, démarrage Windows isolé, contrôle métier et durée. Garder CBT ETW désactivé. Voir [PLANS.md](PLANS.md).

## Preuves et historique
[État détaillé du 29 décembre](docs/archive/STATUS-2026-12-29.md) : identifiants des campagnes, empreintes, chemins d'artefacts et travaux locaux recensés. Les artefacts externes au dépôt ne sont pas livrés ici : les demander à l'opérateur du banc. [Index historique](HANDOFF.md).
