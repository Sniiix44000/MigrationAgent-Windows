# Suivi des blocs modifiés sous Windows

**Étude comparative du 28 décembre 2026** · [Plan de développement et essais](windows-p2v-rd.md) · [Procédure disque entier](system-disk.md#répéter-le-delta-final-depuis-linux)

## Décision proposée

Conserver la copie **bloc à bloc indépendante de l’hyperviseur**. Pour accélérer les précopies, comparer deux approches sur les mêmes images NTFS. La première associe les écritures ETW aux changements d’allocation déjà collectés. La seconde compare les métadonnées des fichiers entre clichés, à la manière de Veeam et Macrium. Tester aussi leur union. Garder la lecture intégrale après arrêt pour établir l’état final exact tant qu’aucun fournisseur ne couvre toute la période et tout le disque.

La première optimisation à mesurer touche **les deux extrémités**. Une petite liste de blocs à envoyer peut encore demander une lecture complète à la source, une relecture de la base et deux passes sur la cible. Accélérer la détection sans mesurer ces coûts ne permet pas de prévoir l’interruption.

### Ce que montrent nos propres essais

| Observation du dépôt | Conséquence pour le choix |
| --- | --- |
| [USN et extents, 30 novembre](../STATUS.md#historique-technique) — 8 blocs couverts sur 20, 4 références non résolues sur 10. | Un fichier supprimé ou déplacé oblige à connaître aussi son état antérieur. Ce résultat porte sur le prototype testé, pas sur toutes les variantes du journal. |
| [Matrice NTFS, 9 décembre](windows-p2v-rd.md#outil-de-qualification-etw) — ETW seul couvre 12 des 19 blocs modifiés malgré des compteurs de perte nuls. Le rejeu du **même essai** avec les deux bitmaps atteint 19 sur 19, avec 16 faux positifs. | Une session ETW saine peut manquer des blocs. Une différence d’allocation apporte un signal distinct. |
| [Réutilisation NTFS, 11 décembre](../STATUS.md#historique-technique) — 28 sur 28, 33 candidats, 5 faux positifs sur un disque de données de 12 Gio. Seize clusters sont restés alloués aux deux points tout en changeant de contenu. | La comparaison des seuls bits d’allocation laisserait passer ce cas. Ce test ne couvre ni le disque système ni la fin de l’arrêt. |
| [Application sur LVM-thin](system-disk.md#résultats-du-laboratoire-système) — pour 64 Gio et 64 Mio effectivement écrits, 11 min 58 s de contrôle, 56 ms d’écriture, 363 ms de synchronisation, 5 min 28 s de vérification. | Dans cet essai de delta de partition, les lectures de contrôle ont dominé les 17 min 26 s. Refaire la mesure sur le chemin disque entier avant de prévoir un gain. |

Ces chiffres viennent des comptes rendus du projet. Ils ne constituent ni un nouveau banc Windows ni un comparatif de débit entre éditeurs.

### Contrôle local du moteur hors ligne

Le 28 décembre, le [banc synthétique reproductible](../scripts/compare-offline-cbt.py) a exécuté les commandes de l’agent sous Linux sur deux paires d’images GPT de 64 Mio + 128 Kio, l’une avec secteurs de 512 octets, l’autre de 4 096 octets. Les partitions sont factices, sans Windows ni NTFS. Les mutations touchent sept blocs, dont un espace entre partitions, une remise à zéro, une écriture à cheval sur deux blocs et le dernier bloc partiel.

| Calcul du delta | Lecture de la base RAW | Lecture de la vue courante | Entrée supplémentaire |
| --- | ---: | ---: | --- |
| Comparaison intégrale | 67 239 936 octets | 67 239 936 octets | Aucune carte |
| Manifeste de référence | 0 octet | 67 239 936 octets | Manifeste de 2 148 octets préparé par lecture de la base |
| Carte synthétique exacte | 67 239 936 octets | 6 422 528 octets | Liste des blocs injectée et empreinte finale calculée séparément |

Les compteurs portent seulement sur le calcul du delta. Ils excluent notamment le contrôle GPT préalable, la création du manifeste, le calcul indépendant des empreintes et l’application. **La carte est fabriquée à partir du scénario connu.** Aucune détection automatique Windows n’a été mesurée. Dans chaque géométrie, les trois deltas sont identiques et les trois images reconstruites ont été relues et comparées octet par octet. La modification d’un octet du manifeste et l’omission du bloc interpartitions dans la carte ont chacune entraîné un refus sans publication de delta.

Pour reproduire depuis la racine du dépôt avec Go et Python 3, prévoir environ 350 Mio temporaires. Le script génère et vérifie uniquement ses propres images.

```bash
go build -o ./bin/migrationagent ./cmd/migrationagent
python3 scripts/compare-offline-cbt.py --agent ./bin/migrationagent
```

**Conséquence.** Un candidat de recherche consiste à combiner un manifeste lié à une génération immuable et une carte qualifiée pour éviter la relecture de la base brute et limiter la lecture courante. Il faudrait vérifier chaque plage modifiée, protéger les blocs hérités et faire évoluer le contrat de vérification. La concaténation des empreintes de blocs ne fournit pas le SHA-256 du disque entier. Les contrôles actuels restent obligatoires.

## Comment lire les offres

Un **cliché** fixe la vue à lire. Un **suivi des changements** donne des adresses à relire. Une **réplication continue** peut aussi transporter le contenu des écritures. Une **comparaison d’empreintes** décide quels octets envoyer après lecture. La **déduplication** réutilise des données déjà stockées. Ces mécanismes se combinent et n’économisent pas les mêmes opérations.

La question discriminante est la suivante. Quand un bloc ne figure pas dans le delta, qu’est-ce qui établit que la copie antérieure est encore correcte, y compris si le service a cessé de fonctionner ou si le disque a été modifié ailleurs ?

Les sections suivantes s’appuient sur les guides, notes de support et spécifications des éditeurs et des projets. Les versions sont celles des documents cités. Les recommandations pour notre agent sont des déductions de conception. L’étude couvre les grandes familles techniques et un échantillon de produits, sans accès au code propriétaire ni essai de ces produits.

## Les quatre références demandées

### Acronis Cyber Protect

Le guide de Cyber Protect 17 décrit un suivi continu des modifications de blocs pour les sauvegardes disque de machines physiques Windows et de VM, exploité en incrémental et en différentiel. La validation d’une sauvegarde peut nécessiter les blocs récupérables des sauvegardes précédentes. Acronis conseille aussi de tester la restauration d’un système. [Cyber Protect 17, p. 373–374](https://dl.acronis.com/u/cyberprotect/guide/17/AcronisCyberProtect_17_userguide_en-US.pdf#page=374) · [Cyber Backup 12.5, CBT](https://www.acronis.com/en/support/documentation/AcronisCyberBackup_12.5/changed-block-tracking.html)

Le mode secteur par secteur de Backup 12.5 inclut l’espace non alloué et les secteurs libres. Il s’agit d’une option de périmètre. Les passages consultés ne précisent ni le format du journal CBT Windows ni la garantie de couverture après arrêt brutal, ni la compatibilité de chaque combinaison d’options. [Mode secteur par secteur](https://www.acronis.com/en/support/documentation/AcronisBackup_12.5/36354.html)

**À retenir.** Enregistrer dans chaque manifeste la portée exacte de la copie et le dernier point validé. Prévoir un test de démarrage et de transaction applicative sur un clone isolé, même si les empreintes sont correctes.

### Dell AppAssure et Quest Rapid Recovery

AppAssure 5.4.3 et Rapid Recovery 6.9 décrivent un pilote filtre attaché aux volumes montés. Il suit les modifications par blocs jusqu’au prochain cliché. VSS assure la coordination de la capture. Une note Quest décrit un cas où l’agent ne peut plus lire le journal AALog et doit refaire une image de base. [Dell AppAssure, guide 5.4.3, p. 175](https://i.dell.com/sites/doccontent/shared-content/data-sheets/en/Documents/appassure_5_4_3_userguide_en-us.pdf#page=175) · [Quest, points de récupération](https://support.quest.com/technical-documents/rapid-recovery/6.9/user-guide/41) · [Quest, perte d’accès à AALog](https://support.quest.com/kb/4384102/protected-machine-takes-repeated-base-image-to-inaccessible-aalog-change-log-file-)

**À retenir.** Séparer la vie du suivi de celle d’un transfert. Un enregistrement manquant ou illisible doit déclencher une resynchronisation explicite. La portée « volume monté » laisse à traiter GPT, EFI, espaces interpartitions et mutations hors du chemin surveillé. Le modèle présuppose un pilote.

### OpenText Migrate pour Windows et PlateSpin Migrate

OpenText Migrate entretient un miroir par réplication continue à l’octet. Le guide Windows 8.5.7 décrit les fichiers et répertoires NTFS/ReFS, les attributs, les flux alternatifs, les exclusions et la gestion particulière de l’état système pour les migrations de serveur entier. Il présente des files source et cible et un choix de bascule permettant d’appliquer les données reçues avant le démarrage. [Présentation de la réplication](https://www.opentext.com/en/media/data-sheet/opentext-migrate-ds-en.pdf#page=2) · [Guide Windows 8.5.7, rubriques sur les données répliquées et les files](https://download.doubletake.com/_download/8.5/8.5.7.0/Docs/Migrate/Windows/MigrateWindowsUsersGuide.pdf) · [Choix de bascule](https://download.doubletake.com/_download/8.5/8.5.4.0/Docs/OpenText/Migrate/Windows/MigrateWindowsUsersGuide.pdf#page=102)

Le guide **PlateSpin Migrate 2020.2** distingue transfert fichier et transfert bloc sous Windows, coordination VSS, pilotes BBT et synchronisation sans pilote dans certains scénarios de cluster. Les deux guides décrivent des chemins différents. Rien ne permet de transposer la variante cluster à tout disque physique Windows. [Méthodes de transfert PlateSpin](https://www.microfocus.com/documentation/platespin/platespin-migrate-2020-2/migrate-user/data-transfer-methods.html) · [Cas des clusters](https://dlm.microfocus.com/documentation/platespin/platespin-migrate-2020-2/migrate-user/windows-cluster-prereqs.html)

**À retenir.** Reprendre la préparation de la cible, la répétition isolée et le vidage vérifié des files. Exiger une confirmation durable du dernier lot appliqué. Un miroir de fichiers et d’état système a un autre critère de réussite qu’une égalité RAW après l’arrêt.

### Veeam Agent for Microsoft Windows

En sauvegarde de volume NTFS, le mécanisme par défaut lit la table des fichiers de NTFS (MFT), compare les empreintes de métadonnées au point précédent et lit dans VSS les blocs des fichiers concernés. L’absence des empreintes peut imposer la lecture de tous les blocs du cliché. Les grands fichiers souvent modifiés constituent un cas coûteux. [Mécanisme par défaut](https://helpcenter.veeam.com/docs/agentforwindows/userguide/backup_cbt_default.html)

L’option avancée est un filtre de classe des volumes. Elle suit les changements dans des fichiers VCT et étend la prise en charge à d’autres systèmes de fichiers. Un arrêt brutal peut obliger à tout relire. Après modification sous un autre système d’exploitation, Veeam prévoit une nouvelle sauvegarde complète ou une réinitialisation du suivi. [Pilote CBT, fonctionnement et limites](https://helpcenter.veeam.com/docs/agentforwindows/userguide/backup_cbt_driver.html)

**À retenir.** Ajouter un comparateur de métadonnées NTFS entre **deux vues figées**, capable de travailler après une interruption du service. Le faire concourir avec ETW sur de petits fichiers, puis sur une base de données volumineuse. Reconstituer des candidats après redémarrage ne prouve pas la continuité d’observation du disque.

## Autres produits et méthodes comparables

Dans les tableaux, les liens de la première colonne mènent aux sources des constats. La dernière colonne indique le choix proposé pour MigrationAgent.

### Agents de sauvegarde Windows

| Produit et sources | Comportement documenté | Application au projet |
| --- | --- | --- |
| Macrium Reflect X · [CBT](https://kbx.macrium.com/macrium-reflect-x/macrium-changed-block-tracker) · [Rapid Delta Clone](https://kbx.macrium.com/macrium-reflect-x/rapid-delta-cloning) | Comparaison MFT historique. Le pilote MRCBT suit aussi TRIM et surveille une séquence de redémarrages NTFS. En cas d’écart, retour à la méthode historique. Le clonage rapide vérifie l’origine commune des volumes NTFS. | Tester un changement hors agent et une cible altérée. La simple concordance des GUID ne suffit pas. L’exclusion de blocs libérés serait incompatible avec notre portée RAW. |
| [Microsoft DPM](https://learn.microsoft.com/en-us/system-center/dpm/how-dpm-protects-data) | Suivi par filtre de volume et journal des modifications pour les fichiers, puis comparaison des blocs des fichiers concernés. Contrôle bloc par bloc d’une réplique incohérente. | Conserver un chemin distinct de réparation exhaustive. Mesurer l’efficacité de chaque signal ajouté. |
| [Microsoft Azure Backup, agent MARS](https://learn.microsoft.com/en-us/azure/backup/backup-architecture) | Cliché VSS, VHD en cache, empreintes par bloc, puis fusion des sauvegardes incrémentales dans la référence locale. | Préparer le manifeste de référence en amont et comptabiliser le coût de sa mise à jour. |
| [Commvault OSDP C-Mode](https://documentation.commvault.com/v11/commcell-console/osdp_c_mode_optimized_block_level_replication.html) | Deux méthodes dans ce mode précis. La comparaison par empreintes lit tout le volume. Le filtre évite cette passe, avec retour aux empreintes après certains événements dont un changement de GUID sous Windows. | Distinguer une perte de suivi réparable par comparaison d’un changement d’identité qui impose un nouvel inventaire. |
| [Arcserve UDP 9, pilote](https://documentation.arcserve.com/Arcserve-UDP/Available/9.0/ENU/Bookshelf_Files/HTML/UDPWUG/Content/Agent_for_Windows_User_Guide/udpw_sc09_install_using_the_installation_wizard.htm) · [Vérification](https://documentation.arcserve.com/Arcserve-UDP/Available/9.0/ENU/Bookshelf_Files/HTML/UDPWUG/Content/Agent_for_Windows_User_Guide/udpw_how_verify_backups_work.htm) | Le guide Windows requiert le pilote pour les modes incrémental et vérification. La vérification compare tous les blocs source et sauvegarde les différences. | Chiffrer une resynchronisation en lectures et en écritures séparées. |
| [Datto Windows Agent](https://continuity.datto.com/help/Content/kb/siris-alto-nas/360000314666.html) · [Differential Merge](https://continuity.datto.com/help/Content/kb/siris-alto-nas/200554185.html) | Si l’état local de suivi est inaccessible, une comparaison avec les volumes protégés peut corriger la dernière réplique. | Simuler droits insuffisants, fichier d’état illisible et perte du support de journal. Conserver la base intacte pendant la réparation. |
| [UrBackup, pilote Windows](https://www.urbackup.org/cbt_faq.html) · [Persistance](https://www.urbackup.org/CbtUserManual.pdf#page=3) | Pilote noyau distinct du client. Sans persistance en cas de panne, arrêt brutal et perte de la carte vont ensemble. La persistance peut pénaliser les écritures aléatoires. | Mesurer la latence des applications sous suivi. Ne déduire aucun droit d’intégration de la licence du client. |
| [Dell PowerProtect Data Manager, agent de fichiers](https://www.dell.com/en-us/infohub/articles/dell-powerprotect-data-manager-file-system-backup-and-recovery) | La sauvegarde par blocs décrite parcourt les blocs utilisés du système de fichiers. | Garder les secteurs libres dans le profil exact. Une image limitée aux blocs alloués nécessiterait un autre contrat. |
| [NAKIVO, machines physiques](https://helpcenter.nakivo.com/User-Guide/Content/Overview/Physical-Machine-Backup.htm) · [Options](https://helpcenter.nakivo.com/User-Guide/Content/Backup/Creating-Physical-Machine-Backup-Jobs/Backup-Job-Wizard-for-Physical-Machines-Options.htm) | Transmission des seuls blocs modifiés. Le guide de l’option propriétaire parle d’une lecture de tous les disques et emploie le terme « VM » même sur la page physique. | Aucun gain de lecture physique chiffrable à partir de cette seule documentation. |
| [Synology Active Backup for Business, Windows DSM 6](https://kb.synology.com/en-ca/DSM/help/ActiveBackup/activebackup_business_pc_device?version=6) | Le guide lie les clichés VSS à la détection des blocs modifiés entre sauvegardes. L’algorithme interne n’y est pas précisé. | Ne pas en déduire l’existence d’une API publique de différentiel VSS. |
| [Veritas NetBackup Accelerator](https://www.veritas.com/support/en_US/doc/18716246-126559472-0/v64540182-126559472) · [Rescan forcé](https://www.veritas.com/support/en_US/doc/18716246-157328516-0/v64160124-157328516) | Journal de modifications Windows et historique du client pour accélérer la sélection de fichiers. Option de réexamen forcé selon la politique. | USN peut orienter un contrôle de fichiers. La GPT et les écritures brutes exigent une autre couverture. |
| [Arcserve ShadowProtect SPX](https://documentation.arcserve.com/Arcserve-ShadowProtect/Available/ENU/SPX_ug/Content/ShadowProtect_SPX_UG/Image-Chain-Browser.htm) | L’explorateur présente la base et la chaîne des images incrémentales du volume. | Rendre visibles la parenté des générations et les dépendances de restauration. Ce guide n’établit pas le mécanisme de suivi. |

### Réplication et migration continues

| Produit et sources | Comportement documenté | Application au projet |
| --- | --- | --- |
| AWS MGN · [Agent](https://docs.aws.amazon.com/mgn/latest/ug/Agent-Related-FAQ.html) · [Réplication et reprise](https://docs.aws.amazon.com/mgn/latest/ug/Replication-Related-FAQ.html) | Après la lecture initiale, l’agent intercepte les écritures. AWS distingue retard temporel et volume en attente. Un arrêt brutal ou une modification des disques peut déclencher une relecture complète avec envoi des seules différences. | Afficher les octets restant à appliquer et l’âge du dernier point confirmé. Une reprise sans rescan exige une preuve propre au fournisseur. |
| [Azure Migrate avec agent](https://learn.microsoft.com/en-us/azure/migrate/agent-based-migration-architecture?view=migrate) · [Site Recovery et VSS](https://learn.microsoft.com/en-us/azure/site-recovery/vmware-physical-manage-mobility-service) | L’agent s’intègre à la pile de stockage et intercepte les écritures en mémoire pour répliquer les blocs. Site Recovery documente un fournisseur VSS pour les points applicatifs. | Un flux de données écrites peut éviter des relectures. Une trace d’offsets ETW laisse les données à récupérer dans une vue cohérente. |
| [Zerto, réplication continue](https://www.zerto.com/wp-content/uploads/2017/01/ZVR-Protecting-Oracle-Databases-Best-Practices-v2.pdf#page=10) · [Resynchronisations](https://help.zerto.com/bundle/Admin.HV.97.HTML/page/VPG_Synchronization_Triggers.htm) | Copie asynchrone d’écritures de VM et journal. Selon l’incident de liaison ou de stockage, une nouvelle synchronisation est nécessaire. | Définir les transitions après coupure réseau, saturation ou perte du journal. Cette architecture dépend de la plateforme dans le cas décrit. |
| [Windows Storage Replica](https://learn.microsoft.com/en-us/windows-server/storage/storage-replica/server-to-server-storage-replication) · [Modes et amorçage de la réplication](https://learn.microsoft.com/en-us/windows-server/storage/storage-replica/storage-replica-overview) | Réplication de volumes avec journal. Les prérequis serveur à serveur excluent notamment le volume système et les fichiers de pagination ou de vidage mémoire. | Option de comparaison pour les données Windows. Hors du chemin de migration du disque système. |
| [SQL Server, envoi des journaux](https://learn.microsoft.com/en-us/sql/database-engine/log-shipping/fail-over-to-a-log-shipping-secondary-sql-server) | Une base secondaire récupère la suite des journaux, y compris les derniers disponibles lors de la bascule. | Alternative par application si le besoin devient la continuité d’une base. Elle ne reproduit ni l’OS ni le disque. |

### Suivi natif de la plateforme et du stockage

Ces interfaces ne seraient interrogées que sur une source qui les expose et pour laquelle la génération de départ est établie. La simple présence de Proxmox ou de ZFS **à destination** ne révèle pas les modifications d’un disque source physique.

| Source du suivi | Propriété exploitable | Condition de réutilisation |
| --- | --- | --- |
| [VMware vSphere, QueryChangedDiskAreas](https://developer.broadcom.com/xapis/vcenter-storage-monitoring-service-api/latest/vim.VirtualMachine.html#queryChangedDiskAreas) | Intervalles modifiés depuis un changeId jusqu’au snapshot interrogé. | Lier le disque virtuel, le changeId et les deux vues réelles. Parcourir le disque jusqu’au dernier octet. Une base VSS de même date ne suffit pas. |
| [Hyper-V, RCT](https://learn.microsoft.com/en-us/windows/win32/api/virtdisk/nf-virtdisk-querychangesvirtualdisk) | Plages modifiées depuis un identifiant scellé sur un disque virtuel. | Vérifier les plages et la longueur réellement traitée à chaque appel. API spécifique aux disques virtuels. |
| [QEMU, dirty bitmaps](https://www.qemu.org/docs/master/interop/bitmaps.html) · [Proxmox Backup Server](https://pbs.proxmox.com/docs-3/technical-overview.html) | QEMU peut maintenir, fusionner et persister des bitmaps en qcow2. Une carte incohérente est inutilisable. PBS peut relier les blocs modifiés aux fragments à envoyer. | Conserver les changements du cycle suivant pendant l’envoi. Une carte désactivée peut manquer des écritures sans être signalée incohérente. |
| [Ceph RBD, export-diff](https://docs.ceph.com/en/tentacle/man/8/rbd/) · [Format différentiel](https://docs.ceph.com/en/latest/dev/rbd-diff/) | Le flux décrit les snapshots, la taille et les plages écrites ou remises à zéro. | Distinguer explicitement une plage à préserver d’une plage à écraser par des zéros. |
| [OpenZFS, send](https://openzfs.github.io/openzfs-docs/man/master/8/zfs-send.8.html) · [Réception](https://openzfs.github.io/openzfs-docs/Basic%20Concepts/Operations/Send%20and%20Receive.html) | Envoi incrémental d’un jeu de données depuis un instantané ou un signet. | La lignée doit être compatible à la réception. Réserver ce flux aux sources de stockage adaptées. |
| [Linux, dm-era](https://docs.kernel.org/admin-guide/device-mapper/era.html) | Le périphérique logique enregistre les blocs écrits par période numérotée. | Utile sur un chemin d’E/S Linux instrumenté à l’avance. Démarrer Linux après Windows ne reconstitue pas les écritures antérieures. |

## Quelle information Windows fournit réellement

### Cohérence du cliché

Notre [collecteur VSS](../internal/vss/capture.ps1) crée un cliché `ClientAccessible`. Microsoft précise que ce contexte fonctionne **sans participation des writers**. Un writer est le composant par lequel une application prépare ses données avant le point de capture. Pour une base répartie sur plusieurs volumes, les inclure dans un seul ensemble et vérifier les writers requis à chaque étape. Un cliché de volume ne fixe pas simultanément la GPT ou le reste du disque. [Contextes VSS](https://learn.microsoft.com/en-us/windows/win32/api/vss/ne-vss-vss_snapshot_context) · [Ensembles](https://learn.microsoft.com/en-us/windows/win32/vss/shadow-copies-and-shadow-copy-sets) · [Cycle de sauvegarde](https://learn.microsoft.com/en-us/windows/win32/vss/overview-of-processing-a-backup-under-vss) · [État des writers](https://learn.microsoft.com/en-us/windows/win32/vss/determining-writer-status)

Pour une précopie coordonnée, vérifier le schéma de chaque writer avant de demander `VSS_BT_COPY`. Un writer qui ne prend pas en charge ce schéma peut recevoir une sauvegarde complète, avec des conséquences possibles sur la politique existante. Contrôler aussi les exclusions et les modifications propres au cliché. Elles peuvent créer un écart entre vue VSS et état brut du disque. [Types de sauvegarde](https://learn.microsoft.com/en-us/windows/win32/api/vss/ne-vss-vss_backup_type) · [Exclusions VSS](https://learn.microsoft.com/en-us/windows/win32/vss/excluding-files-from-shadow-copies)

### Signaux de changement sans nouveau pilote

| Signal et documentation | Ce que l’on peut en tirer | Cas à vérifier |
| --- | --- | --- |
| [DiskIo](https://learn.microsoft.com/en-us/windows/win32/etw/diskio-typegroup1) · [Compteurs ETW](https://learn.microsoft.com/en-us/windows/win32/api/evntrace/ns-evntrace-event_trace_properties) · [AutoLogger](https://learn.microsoft.com/en-us/windows/desktop/ETW/configuring-and-starting-an-autologger-session) | Numéro de disque, position et longueur. Les compteurs signalent certaines pertes. La collecte précoce a des limites propres aux fournisseurs et au démarrage. | Session remplacée sous le même nom, tampons perdus, activité avant démarrage et après fermeture. Une trace de démarrage ne comble pas rétroactivement une interruption. |
| [Bitmap du volume](https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-fsctl_get_volume_bitmap) | Différence bit à bit des allocations de deux clichés. | Un cluster occupé aux deux points peut avoir été écrasé ou libéré puis réutilisé. Un cluster libéré doit être relu pour une copie RAW. |
| [MFT](https://learn.microsoft.com/en-us/windows/win32/devnotes/master-file-table) · [Plages physiques des fichiers](https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-fsctl_get_retrieval_pointers) | Les enregistrements renseignent sur les attributs et l’emplacement des données non résidentes. On peut comparer les plages anciennes et nouvelles. | Données résidentes, attributs multiples, séquences de réutilisation, fichiers ouverts, flux alternatifs, compression, fichiers creux et écritures directes. Un bloc de contenu peut changer sans différence de métadonnées exploitable. |
| [Journal USN](https://learn.microsoft.com/en-us/windows/desktop/FileIO/change-journal-records) · [Plages à la fermeture](https://learn.microsoft.com/en-us/windows/compatibility/tracking-modified-ranges-of-a-file) · [Activation persistante](https://learn.microsoft.com/en-us/windows/win32/api/winioctl/ni-winioctl-fsctl_usn_track_modified_ranges) | Le journal ordinaire signale les objets concernés. V4 ajoute des plages de fichiers à la fermeture sous conditions. | Rotation, fichiers ouverts, seuils et références disparues. L’activation de la fonction persiste et sa désactivation exige la suppression du journal. Lire seulement ce qui existe. |
| [Fournisseur VSS système](https://learn.microsoft.com/en-us/windows-server/storage/file-server/volume-shadow-copy-service) · [Gestion différentielle](https://learn.microsoft.com/en-us/windows/win32/api/vsmgmt/nf-vsmgmt-ivssdifferentialsoftwaresnapshotmgmt-querydiffareasforsnapshot) · [Format libvshadow](https://github.com/libyal/libvshadow/blob/main/documentation/Volume%20Shadow%20Snapshot%20%28VSS%29%20format.asciidoc) | La copie sur écriture conserve les données antérieures. L’appel cité interroge les zones de stockage du cliché. Il ne livre pas une liste des adresses logiques modifiées entre deux vues. | Examiner les descripteurs, redirections et recouvrements sur des copies de laboratoire. Éprouver saturation, suppression et changement de fournisseur. |

### Limites communes et alternative avec pilote

Les commandes de [gestion de plages, dont TRIM](https://learn.microsoft.com/en-us/windows-hardware/drivers/storage/device-dsm-action-descriptions), les [copies déchargées vers le stockage](https://learn.microsoft.com/en-us/windows-hardware/drivers/ifs/offloaded-data-transfers) et le [clonage de blocs ReFS](https://learn.microsoft.com/en-us/windows-server/storage/refs/block-cloning) justifient des tests dédiés. On ne peut pas attribuer les sept omissions ETW à une commande particulière sur la seule base des offsets. Toute combinaison non testée reste hors du périmètre qualifié.

Un [minifiltre de fichiers](https://learn.microsoft.com/en-us/windows-hardware/drivers/ifs/about-file-system-filter-drivers), un filtre de volume et un [filtre de la pile de stockage](https://learn.microsoft.com/en-us/windows-hardware/drivers/storage/storage-drivers) observent les E/S à des niveaux différents. Si la relecture finale reste trop longue, comparer un fournisseur de stockage déjà présent et un filtre signé autorisé couvrant le disque. Vérifier la [signature du paquet](https://learn.microsoft.com/en-us/windows-hardware/drivers/install/driver-signing), le démarrage, les arrêts brutaux, la charge, le retrait et les conditions d’intégration avant tout essai. La première version du logiciel conserve la contrainte d’absence de nouveau pilote.

## Arbitrage pour la bascule

| Besoin | Chemin proposé | Condition de décision |
| --- | --- | --- |
| Image exacte du disque après arrêt, sans dépendance de plateforme | Précopies VSS, manifeste de base, lecture exhaustive de la source arrêtée, transfert du delta et contrôle complet du candidat. | Chemin de référence à intégrer et à chronométrer. Refuser avant coupure si le budget ne tient pas. |
| Moins de lectures pendant la précopie | Comparaison MFT, ETW et bitmap sur les mêmes clichés. Mesurer aussi la combinaison et les lectures de métadonnées. | Candidats expérimentaux uniquement. Une omission interdit de sauter des lectures requises pour valider la génération. |
| Image exacte sans lecture intégrale après arrêt | Suivi couvrant le disque et la fin de l’arrêt, natif ou par filtre, avec preuves de continuité. | Option conditionnelle. Aucun des essais actuels ne valide ce chemin pour une source Windows quelconque. |
| Reprise au dernier point applicatif avant arrêt | Couper les écritures métier, établir une vue coordonnée, confirmer tous les lots, isoler la source et tester la reprise. | Contrat distinct qui exclut les écritures système ultérieures. Aucun passage automatique à cette variante. |

Le [plan de qualification](windows-p2v-rd.md#ordre-des-travaux) fixe les expériences à conduire avant de changer de chemin.
