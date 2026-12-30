# Références techniques

Le [comparatif des méthodes CBT](cbt-comparatif.md) examine les produits de sauvegarde et de migration, leurs mécanismes de reprise et les limites de chaque approche. Le [plan de qualification](windows-p2v-rd.md#ordre-des-travaux) en déduit les travaux à réaliser sur notre agent.

## Étude de BackupZit, UrBackup et DiskClone

L’examen a porté sur des fichiers publics et leurs notices. L’agent utilise la bibliothèque standard Go, PowerShell 5.1 et les interfaces Windows documentées. Ces projets servent de références de conception. Le choix de la licence du nouveau dépôt reste à décider.

| Référence | Observation | Application envisagée |
| --- | --- | --- |
| [BackupZit, implémentation VSS](https://github.com/Max-Zit/backupzit/blob/main/internal/vss/vss_windows.go) | Le projet isole la gestion des instantanés VSS dans un module Windows et applique un cycle de vie aux ressources natives. | Encapsuler les opérations VSS dans un fournisseur et faire porter la durée de vie des instantanés par l’ensemble exposé aux lecteurs. |
| [UrBackup, ImageBackup.cpp](https://github.com/uroni/urbackup_backend/blob/dev/urbackupserver/ImageBackup.cpp) | Le flux distingue image complète, incrémental, reprise par bloc et réutilisation d’un bitmap précédent lorsqu’il est disponible. | Identifier chaque génération, reprendre sur une plage confirmée et prévoir un recalcul complet si la base du delta est indisponible. |
| [DiskClone](https://github.com/Spruill-1/DiskClone) | Clonage local en C++ avec Win32, VSS et préparation de l’amorçage. Le projet documente les contraintes de déplacement vers un matériel différent. | Étudier séparément la géométrie, les partitions système et le démarrage sur matériel virtuel. Éprouver ces étapes sur une copie isolée. |

[BackupZit](https://github.com/Max-Zit/backupzit#license) et [UrBackup backend](https://github.com/uroni/urbackup_backend) déclarent l’AGPL-3.0 au niveau du dépôt. BackupZit signale une provenance BSD-2-Clause pour une partie de son module VSS dérivée de restic. [DiskClone](https://github.com/Spruill-1/DiskClone#license) déclare la licence MIT. Toute réutilisation future devra vérifier la provenance et les notices du fichier à la révision retenue. Ce jalon contient une implémentation originale à partir de la documentation Microsoft.
