# Relais technique

**Objectif** — Répéter la précopie d’un disque système Windows GPT/UEFI vers l’hyperviseur cible, puis mesurer une bascule de laboratoire. La source est un Windows Server 2025 sous VMware avec un disque GPT de 80 Gio, des secteurs logiques de 512 octets et `C:` en partition 3.

## Essais validés

- **Reconstruction GPT hors ligne.** Les tests Go, `go vet` et les compilations Windows/Linux ont réussi lors de l’implémentation dans le commit `6de2912`. Les agencements GPT originel et reconstruit étaient identiques. La VM isolée a démarré en UEFI avec le profil CPU `x86-64-v2-AES`, puis le fichier `migration-agent-lab.txt` a été relu sur le disque monté en lecture seule.
- **Copie initiale à chaud.** Le cliché de préqualification de `C:` a été créé en 0,83 s avec `ClientAccessible` sans writers. La vue VSS s’arrêtait 4 Kio avant la fin GPT de la partition. Le script a complété cette plage par lecture du disque source et a vérifié le secteur NTFS de secours. Après reprise, 16,25 Gio ont été réutilisés et 63,75 Gio retransférés. La base assemblée de 80 Gio a passé le contrôle SHA-256 intégral et la vérification GPT.
- **Démarrage de la base.** La réplique isolée a atteint le bureau Windows. La réplique avait 63 services automatiques démarrés sur 67. La source en avait 62 sur 68. Les quatre services automatiques arrêtés sur la réplique (`AppXSvc`, `edgeupdate`, `InventorySvc`, `RemoteRegistry`) étaient aussi arrêtés sur la source. Les écarts de configuration et les applications restent à contrôler.
- **Delta à chaud sur clone RAW Btrfs.** Sur 80 902 blocs NTFS comparés, 32 595 différaient. Le transfert compressé a représenté 7,90 Go. L’empreinte SHA-256 de la plage VSS, la GPT et l’empreinte du fichier témoin ont été vérifiées, cette dernière sur le clone monté en lecture seule.
- **Démarrage sur LVM-thin.** Le disque de référence hors ligne a été vérifié octet pour octet contre l’image RAW du delta. La comparaison s’est achevée côté cible malgré la coupure SSH. Un clone LVM-thin isolé a atteint l’écran de verrouillage Windows.

## Delta direct sur LVM-thin

Le 22 novembre 2026, la reprise a comparé les empreintes de tous les blocs du candidat avec celles du cliché VSS conservé après l’arrêt. Sur 80 804 blocs NTFS, 36 673 ont été corrigés. Leur charge utile représente 38,45 Go bruts et 16,96 Go compressés pour les lots confirmés, soit une réduction de 55,9 %. Les connexions SSH interrompues ont été relancées automatiquement.

La GPT principale, la fin de C: hors VSS, WinRE et la GPT de secours ont été synchronisées. Avant démarrage, le SHA-256 de la plage NTFS correspondait au cliché, `sgdisk -v` a validé la GPT et le fichier témoin a été vérifié sur un montage en lecture seule. La réplique sur F-SSD02 a atteint l’écran de verrouillage Windows en UEFI, sans carte réseau.

Après la validation du démarrage isolé, la VM 127 a été raccordée à vmbr0 pour les tests. Elle utilise le DHCP pendant cette phase. L’adressage définitif reste à définir avant la bascule.


Le contrôle après ouverture de session a relevé 61 services automatiques démarrés et 6 arrêtés sur la réplique, contre 62 et 5 sur la source. edgeupdate, InventorySvc, RemoteRegistry et sppsvc étaient arrêtés des deux côtés. Les instances utilisateur cbdhsvc et OneSyncSvc étaient arrêtées sur la réplique, et AppXSvc y était démarré alors qu’il était arrêté sur la source. Git 2.56.1 s’est exécuté et a calculé la même empreinte de git.exe sur la source et la réplique. Ce test de lecture ne couvre pas d’application métier.


Un test fio court sur des volumes LVM-thin temporaires a mesuré 196 Mio/s en écriture séquentielle et 184 Mio/s en écriture dispersée sur F-LOCAL, contre 318 et 310 Mio/s sur F-SSD02. Les écritures dispersées utilisaient des blocs de 1 Mio avec synchronisation tous les 16 blocs. Les volumes temporaires ont été supprimés. Ces mesures ciblent le stockage et la prochaine précopie devra mesurer la chaîne complète, y compris la réception et la vérification des lots.


## À la reprise

1. Identifier et tester une transaction métier représentative si une application cible est retenue.
2. Mesurer les cycles de précopie et chronométrer une bascule de laboratoire de l’arrêt des écritures à la validation du service cible. Utiliser le SSD interne F-LOCAL pour le prochain essai de performance.
3. Intégrer au produit le chemin d’écriture directe testé en laboratoire. Le transfert HTTPS d’artefacts et le script de laboratoire utilisent chacun leur propre chemin gzip.

[Architecture de migration](docs/architecture.md) · [Reconstruction du disque système](docs/system-disk.md) · [Feuille de route du pilote](docs/architecture.md#feuille-de-route-du-pilote)
