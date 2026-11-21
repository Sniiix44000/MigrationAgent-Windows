# Relais technique

**Objectif** — Répéter la précopie d’un disque système Windows GPT/UEFI vers l’hyperviseur cible, puis mesurer une bascule de laboratoire. La source est un Windows Server 2025 sous VMware avec un disque GPT de 80 Gio, des secteurs logiques de 512 octets et `C:` en partition 3.

## Essais validés

- **Reconstruction GPT hors ligne.** Les tests Go, `go vet` et les compilations Windows/Linux ont réussi lors de l’implémentation dans le commit `6de2912`. Les agencements GPT originel et reconstruit étaient identiques. La VM isolée a démarré en UEFI avec le profil CPU `x86-64-v2-AES`, puis le fichier `migration-agent-lab.txt` a été relu sur le disque monté en lecture seule.
- **Copie initiale à chaud.** Le cliché de préqualification de `C:` a été créé en 0,83 s avec `ClientAccessible` sans writers. La vue VSS s’arrêtait 4 Kio avant la fin GPT de la partition. Le script a complété cette plage par lecture du disque source et a vérifié le secteur NTFS de secours. Après reprise, 16,25 Gio ont été réutilisés et 63,75 Gio retransférés. La base assemblée de 80 Gio a passé le contrôle SHA-256 intégral et la vérification GPT.
- **Démarrage de la base.** La réplique isolée a atteint le bureau Windows. La réplique avait 63 services automatiques démarrés sur 67. La source en avait 62 sur 68. Les quatre services automatiques arrêtés sur la réplique (`AppXSvc`, `edgeupdate`, `InventorySvc`, `RemoteRegistry`) étaient aussi arrêtés sur la source. Les écarts de configuration et les applications restent à contrôler.
- **Delta à chaud sur clone RAW Btrfs.** Sur 80 902 blocs NTFS comparés, 32 595 différaient. Le transfert compressé a représenté 7,90 Go. L’empreinte SHA-256 de la plage VSS, la GPT et l’empreinte du fichier témoin ont été vérifiées, cette dernière sur le clone monté en lecture seule.
- **Démarrage sur LVM-thin.** Le disque de référence hors ligne a été vérifié octet pour octet contre l’image RAW du delta. La comparaison s’est achevée côté cible malgré la coupure SSH. Un clone LVM-thin isolé a atteint l’écran de verrouillage Windows.

## Delta direct en pause

La taille de `C:` a diminué de 98 Mio et la partition WinRE adjacente s’est agrandie. Le premier essai s’est arrêté sur le contrôle de géométrie avant toute écriture. Le script adapté compare le nouveau cliché de `C:` aux empreintes de la génération de référence et écrit les différences directement sur le clone candidat. Il prévoit ensuite de synchroniser la GPT principale, les 4 Kio hors VSS en fin de `C:`, la zone WinRE et la GPT de secours.

Le transfert a été arrêté à la demande de l’utilisateur. Le candidat est à l’arrêt et son disque partiellement écrit est conservé. Le dernier pointage journalisé indique **8 448 blocs comparés, 2 166 écrits et 977 Mo compressés transférés**. Un lot était en cours lors de l’arrêt. Ce pointage ne constitue donc pas une confirmation de l’état exact de chaque bloc du candidat. Les régions hors VSS, le SHA-256 final et le démarrage du candidat restent à valider.

Le script et son journal sont conservés dans le répertoire de travail local du laboratoire.

## À la reprise

1. Vérifier si le cliché est encore disponible et contrôler les blocs déjà écrits avant de reprendre. Avec un nouveau cliché, recalculer les différences et vérifier les empreintes du clone partiel avant de le réutiliser.
2. Achever le delta et la synchronisation des régions hors VSS. Vérifier la plage NTFS par SHA-256, les deux GPT et le fichier témoin, puis contrôler le démarrage isolé, les services et les applications.
3. Mesurer les cycles de précopie, puis chronométrer un essai de bascule de l’arrêt des écritures jusqu’à la validation du service sur la cible. Évaluer un pilote de suivi des écritures si le coût de la relecture le justifie.

[Architecture de migration](docs/architecture.md) · [Reconstruction du disque système](docs/system-disk.md) · [Feuille de route du pilote](docs/architecture.md#feuille-de-route-du-pilote)
