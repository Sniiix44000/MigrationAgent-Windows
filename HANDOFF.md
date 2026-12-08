# Relais technique

**Objectif** — Répéter la précopie d’un disque système Windows GPT/UEFI vers l’hyperviseur cible, puis mesurer une bascule de laboratoire. La source est un Windows Server 2025 sous VMware avec un disque GPT de 80 Gio, des secteurs logiques de 512 octets et `C:` en partition 3.

## Confiance TLS de l’agent Windows

**Qualification du 27 novembre 2026.** Le CT 108 a été mis à jour via l’installateur et a conservé la fiche W10-REBOND. Le fichier `/etc/systemd/system/migrationcontroller.service.d/35-agent-trust.conf` fait provisionner le certificat de laboratoire avec l’enrôlement. L’ancien agent a été désinstallé et révoqué. L’agent Windows `0.0.1` tourne sur W10-REBOND (VM 106) et utilise le certificat provisionné. Le certificat de laboratoire a été retiré du magasin racine de la VM. Après redémarrage du service, le contrôleur a accepté un nouvel inventaire à 21 h 14 (Paris). La qualification couvre l’enrôlement et la remontée d’inventaire.

Le certificat autosigné du CT expire le 27 décembre 2026. Pour renouveler le certificat serveur sans réenrôler les agents, utiliser une racine d’autorité interne stable et inscrire cette racine dans les nouveaux fichiers d’enrôlement. [Configuration HTTPS des agents](docs/controller-web.md#https-des-agents-avec-une-autorité-privée)

Un test HTTPS automatisé confirme qu’un même client, avec la seule racine provisionnée à l’enrôlement, accepte deux certificats serveur successifs émis par cette racine pour la même adresse. La suite Go complète passe. Ce test utilise une autorité éphémère et ne change pas le certificat du CT 108.

## Reprendre ici

### Suivi des blocs modifiés (CBT)

**Qualification ETW des 7 et 8 décembre 2026.** La trace Windows 10 Entreprise (build 19045) a livré 924 événements Kernel-Disk d’écriture en UTC sous Windows PowerShell 5.1. Les tests Go couvrent la fragmentation du témoin, les doublons, les événements hors fenêtre ou sur un autre disque et la vérification de l’empreinte XML. Sur Windows Server 2025 Standard Evaluation (build 26100), la reprise de l’ETL a retrouvé les trois écritures du témoin (3 Mio au total). Tracerpt a signalé 143 événements traités et aucune perte. Une nouvelle capture le 8 décembre 2026 a confirmé la finalisation automatique du rapport et la concordance de son SHA-256 avec le XML. La qualification a retrouvé les trois écritures du témoin (3 Mio sur 3 Mio). Tracerpt a signalé 115 événements traités, dont 86 écritures Kernel-Disk, et aucune perte. [Procédure](docs/windows-p2v-rd.md#outil-de-qualification-etw)

**État au 30 novembre 2026.** Le moteur de delta rapporte les octets lus dans la référence et le cliché courant, ainsi que la durée du balayage. Cette durée comprend la lecture, le calcul des empreintes, la comparaison, la compression et l’écriture des blocs modifiés. Le test de reconstruction vérifie également les compteurs sur une image avec un dernier bloc partiel.

**Mesure de référence.** Le script `scripts/measure-cbt-baseline.ps1` capture deux images NTFS via VSS, avec une remise à zéro du fichier témoin entre les captures. Il vérifie les compteurs du balayage et le SHA-256 de l’image reconstruite. La syntaxe PowerShell et le diff Git ont été vérifiés. L’essai VSS reste à exécuter avec une session Windows élevée et un volume dédié. [Procédure de mesure](docs/system-disk.md#mesurer-le-balayage-de-référence-du-cbt)

**Prototype de comparaison.** `migrationagent compare-cbt` compare des offsets de blocs candidats aux différences établies par lecture complète de la base et de l’image courante. Le rapport distingue les changements trouvés, les candidats inutiles et les changements manqués. Le script VSS calcule les candidats à partir des images pour valider le contrôle et son rapport. Cette comparaison reste un banc d’essai, pas une source d’offsets issue d’un journal Windows.

**Prototype USN.** `migrationagent usn-checkpoint -volume X -checkpoint <fichier.json>` crée un point de contrôle sur le journal NTFS; une seconde exécution relève les raisons et références de fichiers depuis ce curseur puis avance le point de contrôle. Le lecteur refuse un autre volume/journal, un curseur tronqué ou invalide. Le script de référence inscrit les deux rapports après les captures VSS et les compare aux différences RAW. Ce prototype ne transforme pas les références de fichiers en offsets de disque: cette étape doit traiter correctement les fichiers supprimés, les flux, les fichiers clairsemés/compressés, les changements de métadonnées et les écritures hors NTFS. Continuer à utiliser le delta par balayage complet.

**Prochaine étape.** Compiler l’agent Windows, exécuter le script sur un petit volume NTFS dédié et relever les compteurs USN ainsi que la comparaison RAW, y compris pour la remise à zéro du témoin. Compléter ensuite l’association File ID → extents et confronter ces plages aux différences intégrales. Toute identité ou continuité de journal invalide doit entraîner un nouveau balayage complet. Le calcul du SHA-256 de l’image finale reste à prendre en compte avant de supprimer des lectures.

À chaque commit, consigner ici l’état du travail, les validations et la reprise, puis pousser le commit vers GitHub et vérifier sa présence sur la branche distante.

**Disque système enregistré dans la console.** Le formulaire permet de choisir un disque existant sur le stockage de la VM et de conserver cette association quand le libellé de cible change. En précopie et en bascule, le contrôleur vérifie l’emplacement Proxmox et demande la confirmation de l’adaptateur. Le précontrôle de l’adaptateur ouvre le périphérique en lecture seule pour vérifier les deux GPT et la partition configurée. Les suites Go et Python passent. Edge à 390 et 1320 px avec API simulée a vérifié le choix du disque, le changement de stockage et la requête de création. Sur le cluster de laboratoire, déployer le contrôleur, l’adaptateur et le binaire Linux de la même révision, puis qualifier le précontrôle sur un disque préparé, un disque vierge et un disque déplacé.

**Association à l’adaptateur Proxmox.** Le hook disque vérifie la connexion configurée, le VMID et le nœud local avant d’accéder à une cible liée. Le contrôle Web donne l’identifiant à reporter dans la configuration. Les tests Python couvrent les écarts et le cas concordant. Renseigner `connectionId` pour les cibles liées avant la mise à jour du hook, puis vérifier au laboratoire le précontrôle concordant et le refus `TARGET_BINDING` sur une entrée de test. [Configuration de l’adaptateur](docs/controller-web.md)

**Réseau de la cible Proxmox.** Le formulaire de création propose les ponts actifs visibles sur le nœud. Les tests Go vérifient la création sans carte, la carte avec lien désactivé et le rejet d’un pont inactif. Edge à 390 et 1320 px avec API simulée a vérifié le changement de nœud, le refus de lecture et l’affichage du réseau après création. Qualifier l’inventaire des ponts et la création avec le jeton du site sur le cluster de laboratoire, puis qualifier le raccordement de la cible à l’adaptateur. [Contrôleur Web](docs/controller-web.md#décisions-et-reprise)

### Reprendre la qualification de W10-REBOND

**Avancement du 28 novembre 2026.** L’agent Windows expose `capture-system` pour créer une base GPT à chaud ou un delta de la partition Windows à partir d’une base RAW vérifiée. La commande exige une sortie sur un autre disque local, contrôle les deux GPT et exige que le cliché VSS expose une partition NTFS complète avec un secteur d’amorçage de secours identique au secteur principal. Elle libère le cliché avant de publier le résultat. Un changement de GPT ou de partition d’amorçage ou de récupération impose une nouvelle base. Les tests Go et `go vet` passent. Le [paquet Windows 0.0.2](bin/windows-system-capture-0.0.2/MigrationAgent-Setup.exe) est construit et prêt pour la qualification sur la VM 106. [Commandes de capture et de vérification](docs/system-disk.md#capture-à-chaud-depuis-windows)

**Accès pour la reprise.** Le poste atteint le contrôleur sur TCP 8443. La VM Proxmox W10-REBOND utilise le nom Windows `DESKTOP-HAA7F4C`. Les suites locales de transfert et de reconstruction GPT ont été relancées avec succès.

**Mise à niveau de l’agent.** Le passage de 0.0.1 à 0.0.2 sur la VM 106 a conservé l’enrôlement. Le [paquet 0.0.2 avec mise à niveau](bin/windows-agent-upgrade-0.0.2/MigrationAgent-Setup.exe) applique désormais une désinstallation du service, un nettoyage des clichés VSS enregistrés par l’agent et une installation du nouveau binaire avec le même enrôlement. Si le service échoue au démarrage, la procédure nettoie le service et tente une seule réinstallation du nouveau binaire. L’installation neuve exige toujours un fichier d’enrôlement. Le partage E$ de la VM 106 répond sur `192.168.3.19`.

La nouvelle procédure a été rejouée sur la VM 106. L’installateur a renvoyé 0, le service 0.0.2 est en cours d’exécution et l’empreinte de l’enrôlement est restée identique. Le scénario avec échec forcé du démarrage reste à qualifier.

**Règle de qualification.** Traiter W10-REBOND comme un serveur physique, comme toutes les sources. Passer par Windows et son agent pour l’inventaire, la capture et le transfert. Utiliser Proxmox uniquement côté cible. Une configuration source dépourvue d’accès à l’hyperviseur et à l’agent invité doit permettre le parcours complet.

**Acquis au 27 novembre 2026.** Windows 10 Entreprise x64, build 19045, démarre en UEFI sur un disque GPT de 72 Gio avec secteurs logiques de 512 octets. La partition **4** (`C:`) est saine, en NTFS et déchiffrée. Le cliché VSS temporaire exposait **76 714 515 456 octets**, exactement la taille de la partition, avec `backupBootMatches=true`. Son retrait a été confirmé. Les accès Windows directs au partage E$ et au Planificateur de tâches fonctionnent. E: dispose de 87,5 Gio libres sur le second disque. F-SSD02 disposait d’environ 293 Gio libres.

**Point d’arrêt.** La commande `capture` de l’agent installé refuse C: parce qu’elle couvre les volumes de données. Windows a bloqué le script de qualification par sa stratégie d’exécution. La tâche ponctuelle a été retirée. Le script et son journal restent sur E: pour diagnostic. La sauvegarde Proxmox de qualification a été annulée pendant l’attente du verrou. Aucune image, aucun transfert et aucune VM cible n’ont été produits.

**Travail restant**

1. **Vérifier le précontrôle sur W10-REBOND.** Utiliser le binaire installé 0.0.2, contrôler l’espace disponible sur E: et confirmer que ce volume appartient à un autre disque que C:.
2. **Capturer une base et un delta depuis W10-REBOND.** Revalider l’espace de travail sur E: et identifier le rôle du second disque. Capturer la base à chaud depuis Windows, relever les empreintes, puis modifier un fichier témoin et capturer un delta lié à cette base.
3. **Qualifier le transfert HTTPS.** Transférer la base et le delta au récepteur, interrompre un transfert après confirmation de blocs, puis vérifier la reprise au bon décalage, les empreintes reçues et l’absence de blocs renvoyés après publication.
4. **Qualifier la cible Proxmox.** Créer une VM UEFI neuve sur le stockage cible, isolée avant le premier démarrage. Importer la base, appliquer le delta pendant que la cible est arrêtée et vérifier le SHA-256 de la partition 4 ainsi que les deux tables GPT. Démarrer la VM isolée, vérifier l’arrivée dans Windows et l’empreinte du fichier témoin, puis confirmer l’arrêt de la cible.
5. **Consigner le verdict et valider le parcours du contrôleur.** Relever la build, la géométrie, les empreintes, les octets transférés et les durées. Après réussite, ajuster la règle de compatibilité pour la configuration qualifiée et rejouer une précopie depuis le contrôleur, avec accès à Windows côté source. Réserver toute bascule réelle à un créneau distinct, avec une mesure de la transaction côté client.



**Parcours Web Proxmox.** La console filtre l’inventaire, actualise les VM et les stockages, et retrouve une tâche acceptée après fermeture du suivi dans le même onglet. Edge à 390 et 1320 px avec API simulée a confirmé la reprise avec un seul ordre de création et le retrait des sélections devenues indisponibles. Qualifier le parcours avec un jeton restreint sur le cluster de laboratoire. [Lire l’inventaire des hyperviseurs](docs/controller-web.md#lire-linventaire-des-hyperviseurs)

**Reprise de la création Proxmox après rechargement.** Le navigateur conserve localement l’identifiant de tâche et les paramètres non sensibles de la VM afin que l’opérateur puisse retrouver la tâche acceptée sans renvoyer une création. Les identifiants d’accès ne sont pas enregistrés. À qualifier dans Edge avec API simulée, y compris après une tâche réussie, un échec et l’effacement du stockage du navigateur.

**Console opérateur.** Edge à 390 et 1320 px avec API simulée a validé le journal filtré par migration et type, le tri des migrations, l’actualisation des connexions et de leur inventaire, la sélection de la source au déploiement et la conservation de l’heure saisie pendant l’actualisation d’une étape. Les horodatages du navigateur sont maintenant formatés en `Europe/Paris`, quel que soit le fuseau du poste ; cette modification reste à qualifier. Qualifier ces parcours sur le contrôleur de laboratoire. [Utiliser le contrôleur Web](docs/controller-web.md)

**Cible Proxmox liée et dossier de diagnostic.** Les tests du contrôleur couvrent la réservation par VMID, le placement et le stockage à l’enregistrement, ainsi que le blocage avant l’adaptateur en cas de cible invérifiable. Edge à 390 et 1320 px avec API simulée a vérifié l’association, le diagnostic après déplacement, l’audit paginé et le téléchargement du dossier. Qualifier ces vérifications sur un cluster réel avec le jeton du site et contrôler que le libellé pointe sur la même cible dans l’adaptateur. [Contrôleur Web](docs/controller-web.md)
**État au 22 novembre 2026.** Le contrôleur Web gère les précopies, les répétitions, les bascules et les retours avec PostgreSQL. Le raccordement VSS/HTTPS et la reprise PostgreSQL ont été vérifiés localement. Le pilotage de Proxmox par le contrôleur reste à qualifier sur le site.

- **Dépôt.** Branche `codex/feuille-de-route-pilote`, dernier commit publié connu `04bfdba`. Le développement récent et ce handoff sont dans les modifications locales.
- **Labo.** La VM 122 est la référence à l’arrêt. La VM 127 est le candidat actif sur `vmbr0` en DHCP, avec `sata0` sur `F-SSD02:vm-127-disk-0`. Prévoir une VM de répétition dédiée, son propre volume et un réseau isolé.
- **Générations.** La référence tourne après chaque précopie vérifiée. La capture finale repart de la dernière génération validée. Après interruption d’une action externe, l’opérateur réconcilie le travail avec son identifiant d’origine.
- **Proxmox.** L’adaptateur vérifie le volume attaché, l’arrêt de la VM, l’isolement réseau et l’empreinte attendue. Le démarrage cible en bascule exige aussi la mise à l’écart de la source. Le pilotage des VM a été testé avec des commandes simulées.
- **Chantiers planifiés.** Ajouter au contrôleur la lecture des cibles par l’API Proxmox et les bascules par groupe à l’heure de Paris. Qualifier d’abord le parcours individuel sur site. [Feuille de route des bascules par groupe](docs/architecture.md#4-planifier-les-bascules-par-groupe)
- **Répétition après reprise.** Déployer l’adaptateur Proxmox et l’agent Linux issus de la même version locale. La répétition vérifie maintenant l’empreinte de départ avant toute écriture et relève les octets qu’elle écrit. Les tests locaux simulent une reprise après une écriture partielle.
- **Écart de 4 Kio.** Windows remonte 84 729 131 008 octets pour le volume NTFS. La partition GPT et le périphérique VSS conservé font tous deux 84 729 135 104 octets. La fin de la partition contient sept secteurs nuls et le secteur de secours NTFS. Ce dernier est lisible dans le cliché et correspond au secteur principal. La cause de l’ancienne mesure de troncature reste à établir. Sur chaque nouveau cliché à qualifier, relever la longueur du périphérique et `backupBootMatches` avec `snapshot-info`.
**Base publiée.** Le précontrôle du 28 novembre a confirmé un disque système de 77 309 411 328 octets, la partition GPT 4 et 93 894 201 344 octets libres sur le disque de transit E:. Le premier essai a révélé que le fournisseur VSS appliquait à `capture-system` le filtre des volumes de données. Le paquet 0.0.2 corrigé a été redéployé. La tâche `MigrationAgent-Capture-8fd1ac33` a publié la base RAW à 21 h 04. Les deux tables GPT ont passé `gpt-info`. Le cliché avait la taille exacte de la partition, 76 714 515 456 octets, et `backupBootMatches=true`. Le rapport final et les empreintes sont à relever dans `E:\MigrationAgent-Qualification-D4ELqB5M\capture-002-8fd1ac33`. La tâche `MigrationAgent-Capture-6eca3be4` attend la base vérifiée avant de créer le fichier témoin et le delta.

**Transfert de qualification.** Le récepteur dédié à cet essai écoute sur `pve01:9443` et publie dans `/data1t/migration-w10-8fd1ac33/receive` sur S-DATA1T. Le transfert de la base s’est terminé après une interruption et une reprise; le reçu confirme le SHA-256 et le rejeu final n’a envoyé aucun octet. Le transfert du delta s’est terminé avec le SHA-256 attendu et un rejeu à `sentBytes=0`. Au 30 novembre, le port 9443 refuse la connexion; les fichiers reçus restent à vérifier sur S-DATA1T. La cible prévue est une nouvelle VM UEFI sans carte réseau, sur F-SSD02.

Le SHA-256 de la partition 4 dans la base a été calculé à 21 h 30 sur Windows. Il vaut `5e80e7f58c3cee76d71eba3c17a15364dda67ba0f9138a17bbc88a57b171255d`. La capture a duré 50 min 18 s, soit 24,4 Mio/s rapportés à la taille logique. [Mesures de référence](docs/system-disk.md#mesures-de-référence-sur-w10-rebond)

**Résultats après reprise (29 novembre 2026).** Le rapport `capture-002-8fd1ac33\result.json` confirme la base et donne le SHA-256 du disque entier `015644f4b30d70071bbc96ebf79efb220f408e88fb5d6c17c09cf04c36dccd6d`; le SHA-256 de la partition 4 est `5e80e7f58c3cee76d71eba3c17a15364dda67ba0f9138a17bbc88a57b171255d`. Le rapport `capture-002-6e9329b9\result.json` confirme le delta lié à cette base : 1 585 blocs modifiés, 1 661 992 960 octets modifiés, 522 977 435 octets stockés et SHA-256 `f0c1c23d1254c97089fd5c53d4d7dca8526947e86da1a23c3b8b0cae6c5648d2`. Le fichier témoin `C:\ProgramData\MigrationAgent-qualification-capture-002-6e9329b9.txt` a pour SHA-256 `cd85feb2638d5ed745292b0b026c50ec1925087edff9e6cd956ac6eace60ee11`.

Le transfert de la base s’est terminé avec le SHA-256 attendu. Après interruption, la reprise a commencé à 75 497 472 octets; le rejeu final indique `sentBytes=0`. Le delta s’est aussi terminé avec le SHA-256 attendu et son rejeu indique `sentBytes=0`. Les reçus sont consignés dans les deux fichiers `transfer-result.json` sous les dossiers de capture correspondants. Le script de qualification a ensuite recalculé les empreintes des deux fichiers reçus sur S-DATA1T et confirmé les valeurs attendues avant la création de la VM.

**Qualification de la cible (29 novembre 2026).** Les deux images reçues sur S-DATA1T ont passé la vérification SHA-256 du script de qualification. La VM UEFI 110 a été créée sur F-SSD02 sans carte réseau. Le delta a été appliqué sur la cible arrêtée; `apply.json` rapporte une partition de 76 714 515 456 octets, 663 707 648 octets écrits et l’empreinte finale `b7ed93883ffbac321832ac8c99dfceb4a6c252a3cad26a184c35314f9141f9ef`. `sgdisk -v` ne signale aucun problème GPT. La capture de console de 08 h 29 montre l’écran de verrouillage Windows. Après arrêt à 08 h 30, le contrôle du fichier témoin a réussi avec l’empreinte attendue. L’historique Proxmox confirme ensuite l’arrêt et la suppression de la VM 110, terminée avec le statut `OK` le 29 novembre à 22 h 15. La VM et son volume ne sont plus présents.

**État du récepteur et nettoyage.** Au 30 novembre, aucune unité de réception n’est active et aucun processus n’écoute sur le port 9443. Le dossier de qualification ne contient pas de jeton ni de clé privée; `receiver.pem` ne contient qu’un certificat public. Les tâches planifiées de capture et de transfert de Windows restent à supprimer. Depuis ce poste, le partage E$ est lisible, mais les interfaces distantes Task Scheduler et WinRM refusent l’authentification ou la configuration nécessaire; aucune tâche n’a été supprimée. Les rapports et images de qualification restent conservés sur E: et S-DATA1T.

Le script de qualification `/data1t/migration-w10-8fd1ac33/qualify-target.sh` a passé `bash -n` et a été exécuté sur `pve01`; les résultats ci-dessus confirment l’application et le démarrage isolé. L’unité du récepteur est déjà arrêtée et le port 9443 est fermé. Supprimer les tâches Windows terminées depuis une session Windows autorisée, puis conserver les images et rapports jusqu’à décision sur leur rétention.


### Chantier à reprendre · Installateurs et journalisation

L’implémentation a été mise en pause à la demande de l’utilisateur. Le brouillon de code est conservé dans l’arbre de travail, avec les autres modifications locales. Reprendre ce chantier lorsque l’utilisateur demande de poursuivre le développement.

**Décisions validées**

- Livrer `MigrationAgent-Setup.exe` avec Inno Setup pour Windows Server x64. L’agent sert uniquement pendant l’intervention. L’EXE peut rester non signé chez un client si sa politique Windows l’autorise. En cas de refus de la politique, une variante Authenticode est possible.
- Déployer depuis le Web via `ADMIN$` avec un lancement silencieux par un moyen déjà autorisé sur le site, sans WinRM. Vérifier l’empreinte SHA-256 du paquet approuvé. Si le lancement distant est indisponible, utiliser le même EXE sur la VM et l’enrôler auprès du contrôleur. L’installation et le retrait concernent uniquement les ressources de l’agent. Lors du retrait, révoquer son accès, arrêter son service et libérer ses clichés VSS. Conserver les journaux système et d’audit Windows.
- Installer le contrôleur Linux livré avec son binaire via `sudo bash install-controller.sh`. Utiliser une base PostgreSQL dédiée, un certificat HTTPS du site et systemd. Une relance doit préserver les jobs et la configuration.
- Couvrir tout le projet avec un journal opérateur lisible et un journal technique structuré, côté contrôleur et côté agent. Couvrir le déploiement, l’inventaire, la capture, le transfert, l’application, la vérification, la bascule, la reprise et le retrait. À chaque échec, fournir un code stable et explicite, un message en français et une action corrective quand elle est connue. Exclure les identifiants, mots de passe et jetons des deux journaux.

**Où reprendre**

1. **Construire l’EXE.** Reprendre `scripts/build-windows-installer.ps1` et `scripts/migration-agent.iss`. La dernière tentative s’est arrêtée sur une erreur de syntaxe PowerShell dans le script de build. Corriger les apostrophes typographiques utilisées dans des chaînes entre guillemets simples, puis relancer la compilation. Le compilateur portable Inno Setup 7.1.1 est disponible dans `../../work/inno-setup-7.1.1-portable/ISCC.exe` depuis le dépôt.
2. **Qualifier le cycle Windows.** Le brouillon comporte déjà le service, l’enrôlement HTTPS et le suivi des clichés VSS propres à l’agent. Le hook de déploiement SMB est dans `scripts/windows-deployment-hook.py` et le lancement sur la VM dans `scripts/run-windows-installer.ps1`. Configurer et tester le lanceur autorisé du site dans le labo. Tester l’installation manuelle et silencieuse, le refus de l’EXE, l’interruption pendant l’installation, l’enrôlement, la révocation et le nettoyage après désinstallation. Vérifier qu’un échec partiel n’empêche pas une relance.
3. **Construire et qualifier la distribution Linux.** La syntaxe Bash et l’aide de [l’installateur](scripts/install-controller.sh) ont été vérifiées. L’installation complète reste à qualifier.
   - Compiler le contrôleur pour Linux. Si la lecture des métadonnées Git bloque la compilation dans le workspace, utiliser `-buildvcs=false` ou une configuration Git autorisée. Placer le binaire et `install-controller.sh` dans le même paquet.
   - Sur une VM Linux vierge avec systemd, lancer `sudo bash install-controller.sh` avec une base PostgreSQL dédiée et un certificat HTTPS valide. Vérifier que le service démarre et que le tableau de bord répond en HTTPS.
   - Créer un job depuis le tableau de bord, relancer le même installateur, puis vérifier que le service répond de nouveau, que le job et son historique restent consultables et que la configuration est conservée.
4. **Terminer la journalisation et la documentation.** Le contrôleur a un début de journal structuré par phase et un export texte par job. L’agent a un début de journaux `debug.jsonl` et `operations.log`. Compléter la couverture des étapes et vérifier que les traces ne contiennent aucun secret. Documenter les commandes d’installation et de retrait après qualification des paquets EXE et Bash.

Les tests Go et `go vet` ont réussi sur un état intermédiaire comprenant les routes d’enrôlement. Relancer la suite sur l’état local actuel. L’EXE final, l’installation sur une VM Windows et l’installation Linux sous systemd restent à valider.

### Première qualification sur site

1. Configurer les adaptateurs avec une cible de précopie arrêtée et isolée, et une VM de répétition distincte avec son propre volume. Lancer le précontrôle sur la cible de précopie. La VM 127 décrite ci-dessus est active sur `vmbr0` et ne satisfait pas ces contrôles dans cet état.
2. Exécuter deux précopies et vérifier la chaîne d’empreintes. Relancer un transfert terminé et vérifier qu’il transmet zéro octet.
3. Rejouer le dernier delta vérifié sur la VM dédiée. Relever les durées par étape et les octets écrits. Vérifier le démarrage Windows et le fichier témoin, puis confirmer l’arrêt de la VM de répétition.
4. Lors d’un créneau convenu, mesurer la durée de bascule entre le clic sur **Basculer la VM** et l’état **Bascule terminée**. Mesurer aussi l’interruption applicative depuis un client distinct, entre la dernière transaction source réussie et la première transaction cible réussie. Les 30,023 s ont été mesurées pour une transaction sur VHD en local. Les essais SMB/NTLM directs entre les clones ont échoué avec les événements 6167.

[Configuration du contrôleur et des adaptateurs](docs/controller-web.md) · [Commandes et contrôles du disque système](docs/system-disk.md)

## Essais validés

- **Reconstruction GPT hors ligne.** Les tests Go, `go vet` et les compilations Windows/Linux ont réussi lors de l’implémentation dans le commit `6de2912`. Les agencements GPT originel et reconstruit étaient identiques. La VM isolée a démarré en UEFI avec le profil CPU `x86-64-v2-AES`, puis le fichier `migration-agent-lab.txt` a été relu sur le disque monté en lecture seule.
- **Copie initiale à chaud.** Le cliché de préqualification de `C:` a été créé en 0,83 s avec `ClientAccessible` sans writers. La mesure de cet essai indiquait une fin de vue VSS à 4 Kio de la fin GPT. Le contrôle ultérieur sur le cliché conservé a mesuré la taille GPT complète. Le script a complété cette plage par lecture du disque source et a vérifié le secteur NTFS de secours. Après reprise, 16,25 Gio ont été réutilisés et 63,75 Gio retransférés. La base assemblée de 80 Gio a passé le contrôle SHA-256 intégral et la vérification GPT.
- **Démarrage de la base.** La réplique isolée a atteint le bureau Windows. La réplique avait 63 services automatiques démarrés sur 67. La source en avait 62 sur 68. Les quatre services automatiques arrêtés sur la réplique (`AppXSvc`, `edgeupdate`, `InventorySvc`, `RemoteRegistry`) étaient aussi arrêtés sur la source. Les écarts de configuration et les applications restent à contrôler.
- **Delta à chaud sur clone RAW Btrfs.** Sur 80 902 blocs NTFS comparés, 32 595 différaient. Le transfert compressé a représenté 7,90 Go. L’empreinte SHA-256 de la plage VSS, la GPT et l’empreinte du fichier témoin ont été vérifiées, cette dernière sur le clone monté en lecture seule.
- **Démarrage sur LVM-thin.** Le disque de référence hors ligne a été vérifié octet pour octet contre l’image RAW du delta. La comparaison s’est achevée côté cible malgré la coupure SSH. Un clone LVM-thin isolé a atteint l’écran de verrouillage Windows.

## Delta direct sur LVM-thin

Le 22 novembre 2026, la reprise a comparé les empreintes de tous les blocs du candidat avec celles du cliché VSS conservé après l’arrêt. Sur 80 804 blocs NTFS, 36 673 ont été corrigés. Leur charge utile représente 38,45 Go bruts et 16,96 Go compressés pour les lots confirmés, soit une réduction de 55,9 %. Les connexions SSH interrompues ont été relancées automatiquement.

La GPT principale, la fin de C: hors VSS, WinRE et la GPT de secours ont été synchronisées. Avant démarrage, le SHA-256 de la plage NTFS correspondait au cliché, `sgdisk -v` a validé la GPT et le fichier témoin a été vérifié sur un montage en lecture seule. La réplique sur F-SSD02 a atteint l’écran de verrouillage Windows en UEFI, sans carte réseau.

Après la validation du démarrage isolé, la VM 127 a été raccordée à vmbr0 pour les tests. Elle utilise le DHCP pendant cette phase. L’adressage définitif reste à définir avant la bascule.


Le contrôle après ouverture de session a relevé 61 services automatiques démarrés et 6 arrêtés sur la réplique, contre 62 et 5 sur la source. edgeupdate, InventorySvc, RemoteRegistry et sppsvc étaient arrêtés des deux côtés. Les instances utilisateur cbdhsvc et OneSyncSvc étaient arrêtées sur la réplique, et AppXSvc y était démarré alors qu’il était arrêté sur la source. Git 2.56.1 s’est exécuté et a calculé la même empreinte de git.exe sur la source et la réplique. Ce test de lecture ne couvre pas d’application métier.


Un test fio court sur des volumes LVM-thin temporaires a mesuré 196 Mio/s en écriture séquentielle et 184 Mio/s en écriture dispersée sur F-LOCAL, contre 318 et 310 Mio/s sur F-SSD02. Les écritures dispersées utilisaient des blocs de 1 Mio avec synchronisation tous les 16 blocs. Les volumes temporaires ont été supprimés. Ces mesures ciblent le stockage et la prochaine précopie devra mesurer la chaîne complète, y compris la réception et la vérification des lots.


## Application directe en Go

- `gpt-apply-direct` prend en charge LVM classique et LVM-thin. La VM cible doit être arrêtée. `-check` ouvre le volume en lecture seule et estime les octets à écrire. L’application regroupe les secteurs contigus modifiés, synchronise le volume et vérifie le SHA-256 NTFS en le relisant.
- La version optimisée prépare les plages de secteurs dans un fichier temporaire privé pendant le contrôle. Elle valide la base et le delta avant la première écriture cible, puis applique les plages sans seconde lecture de la référence ni seconde décompression. Sous Linux, `TMPDIR` doit pouvoir contenir les octets à écrire et 16 octets par plage. Les tests Go, `go vet` et la compilation Linux passent.
- Sur Proxmox, le même GPT synthétique de 64 Mio a validé les deux types de LVM avec la version optimisée. Application de 1 536 octets, reprise de 1 024 octets après simulation d’un arrêt, puis zéro octet à la relance. Le SHA-256 et la comparaison du disque entier concordent. Les deux volumes de test ont été retirés.
- Référence du comparatif Windows sur F-LOCAL en LVM-thin. Sur une image de 64 Gio, la version précédente a écrit 67 109 376 octets à partir d’un delta MAWDLT01. Application en 33 min 49 s, dont 16 min 30 s de contrôle, 11 min 52 s de passe d’écriture et 5 min 27 s de vérification. Le SHA-256 et la GPT ont été validés. La VM 128 a atteint la configuration initiale de Windows en réseau isolé, puis a été supprimée avec ses deux disques à la demande de l’utilisateur.
- Les VM 122 (référence) et 127 (candidat) restent en place. La VM 127 utilise le DHCP pour les essais uniquement. Le LVM classique disposait de 45,77 Gio libres, insuffisants pour le même essai Windows de 64 Gio.

## Comparatif F-LOCAL terminé

Sur `pve01`, la version optimisée a appliqué le même delta à la même image de 64 Gio sur F-LOCAL. L’application a pris **17 min 26 s**, soit **16 min 23 s de moins (48 %)**. La copie initiale, mesurée séparément, a pris 3 min 33 s.

Le contrôle préalable a pris 717 951 ms, l’écriture 56 ms, la synchronisation 363 ms et la vérification finale 327 690 ms. Les deux versions ont écrit 67 109 376 octets. Le SHA-256 NTFS `ff66b53b4ac284f70a60b86f1362f8324d185b4a31880fd354944458199a4cb7` correspond. La GPT a passé `sgdisk -v`, qui a signalé un avertissement d’alignement de la fin de la partition 3. Le journal contient `VERIFIED`, l’unité est sortie avec le code 0 et le retrait de `pve/migration_mwryh1jb_windows` a été confirmé.

```sh
systemctl show migration-lvm-mwryh1jb -p ActiveState -p SubState -p ExecMainStatus
journalctl -u migration-lvm-mwryh1jb --no-pager -n 20
cat /root/migration-lvm-mwryh1jb/windows-apply.json
```

Les résultats du test synthétique sont conservés dans `/root/migration-lvm-mwryh1jb/synthetic.jsonl`.

## Répétition de la transaction fichier

Le 22 novembre 2026, une répétition locale a utilisé deux VHD GPT temporaires de 512 Mio, une partition NTFS de 520 028 160 octets et un récepteur HTTPS sur la boucle locale. La précopie a été envoyée avant le départ du chronomètre.

| Phase | Durée |
| --- | ---: |
| Dernière écriture source, synchronisation et relecture | 0,016 s |
| Capture VSS finale | 8,608 s |
| Démontage de la source | 0,912 s |
| Calcul du delta de 181 527 octets | 0,708 s |
| Transfert HTTPS du delta sur la boucle locale | 0,054 s |
| Application et comparaison SHA-256 | 9,368 s |
| Écriture de la partition reconstruite dans le VHD cible | 8,697 s |
| Montage de la cible | 1,662 s |
| Relecture du témoin source, première écriture cible et relecture | 0,014 s |

La transaction de test a écrit le témoin source avec vidage des écritures sur disque et l’a relu. Après reconstruction, elle a retrouvé ce témoin sur la cible, puis a créé, synchronisé et relu un nouveau fichier sur la cible. **Interruption mesurée pour cette transaction de laboratoire, 30,023 s. Durée totale du scénario, 30,039 s.** Les deux VHD ont été démontés et le récepteur de test a été arrêté.

La mesure couvre le chemin fichier sur un même hôte. La répétition inter-VM reste à exécuter avec le même contrôle côté client, un démarrage Windows sur Proxmox et un transfert sur le réseau de laboratoire. Au moment de l’essai local, deux répliques Windows tournaient déjà et le swap de l’hôte était utilisé à 96 %.

Après la répétition locale, les anciennes VM de test 108, 110 et 124 ont été supprimées à la demande de l’utilisateur. Proxmox a confirmé le retrait de leurs six volumes LVM. La VM 122 est conservée à l’arrêt comme référence et la VM 127 reste en marche comme candidat.

Le partage SMB chiffré `MigrationCutoverLab` a été préparé sur la VM 127 depuis sa console administrateur. Une règle entrante dédiée autorise le port 445 depuis le poste source de laboratoire. Le compte standard `CutoverLab0939ec` a été créé avec l’accès SMB `Change` sur ce partage et un droit NTFS de modification sur son dossier. Le SID machine est identique sur la source et sur la VM 127. Le journal système de 127 contient des événements 6167 aux heures des essais SMB, y compris avec le compte de test. Windows Server 2025 bloque cette authentification entre les deux copies. Prévoir un client de mesure distinct des deux VM, ou une transaction qui ne dépend pas de NTLM entre elles, avant de chronométrer la bascule.

## Qualification du raccordement Windows

- Le cliché `ClientAccessible` conservé sur `C:` expose **84 729 135 104 octets**, exactement la taille de la partition GPT. Le dernier secteur du cliché est lisible et identique au secteur d’amorçage principal. Les **4 096 octets** d’écart concernent la taille du volume Windows. Ils ne sont pas absents de ce cliché. La commande `snapshot-info` donne la longueur du périphérique et contrôle la copie de secours. La reconstruction d’une fin de cliché effectivement tronquée est optionnelle et ne s’applique qu’à la géométrie NTFS vérifiée.
- Sur un VHD GPT de **512 Mio**, deux précopies et un delta final ont été capturés par VSS, envoyés sur HTTPS en boucle locale, préparés par l’adaptateur de réception et reconstruits dans des images GPT. Chaque delta utilisait l’empreinte de la génération précédente. Les trois deltas ont transmis **175 916**, **175 341** et **173 198 octets**. Les relances ont transmis zéro octet. Le SHA-256 de la partition finale était `f1dbe16aa68f3b35923540f9eac0d329430afe22ba9a5bee18053916364ffdba`.
- Le contrôleur a été interrompu pendant un transfert simulé avec PostgreSQL. Au redémarrage, le transfert a conservé son ID et est passé **À réconcilier**. La reprise explicite a terminé la précopie avec une seule capture et deux tentatives de transfert.

[Architecture de migration](docs/architecture.md) · [Reconstruction du disque système](docs/system-disk.md) · [Feuille de route du pilote](docs/architecture.md#feuille-de-route-du-pilote)

## Reprise du chantier Web Proxmox

La création Web accepte un disque RAW vierge sur LVM ou LVM-thin pour une taille source exprimée en Gio entiers. Proxmox reçoit une seule demande de création de VM arrêtée, avec OVMF, Q35, disque EFI et `sata0`. La console relit ensuite les disques candidats sur le stockage enregistré et affiche les paramètres du volume pour l’adaptateur. La création sans disque reste disponible.

Les tests Go, `go vet`, la vérification JavaScript et le parcours Edge à 390 et 1320 px avec API simulée ont réussi. Sur le cluster de laboratoire, utiliser un VMID dédié et un jeton restreint pour vérifier la création, le disque et le lien désactivé. Comparer la taille en octets de `sata0` à celle de la référence GPT vérifiée. Initialiser le disque, renseigner l’entrée autorisée dans `proxmox-disks.json`, puis vérifier le précontrôle et le refus `TARGET_BINDING` sur une entrée de test. Reprendre ensuite les deux précopies Web, la reprise HTTPS et le démarrage isolé. [Procédure opérateur](docs/controller-web.md#lire-linventaire-des-hyperviseurs)
