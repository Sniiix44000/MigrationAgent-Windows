# Objectifs du pilote

Livrer un parcours de migration P2V et V2V de Windows Server 2025 x64 vers Proxmox VE sur LVM-thin. Le premier profil est un disque système GPT/UEFI non chiffré, de géométrie stable, avec secteurs logiques de 512 octets et Windows, données et journaux applicatifs sur `C:` en NTFS. Le contrôleur, sa base et le récepteur restent sur site. L’opérateur fixe le budget par serveur et autorise la bascule. [Périmètre du pilote](docs/architecture.md#feuille-de-route-du-pilote)

## Critères d’acceptation

- Créer la base à chaud avec VSS et consigner le niveau de cohérence obtenu. Pour un profil qui exige des writers, vérifier leur succès et capturer ensemble les volumes concernés.
- Vérifier l’égalité du disque cible avec le disque source arrêté, y compris les dernières écritures de Windows, les GPT, EFI, NTFS et les plages hors partitions. Vérifier le démarrage isolé et les contrôles métier retenus avant la mise en trafic.
- Préserver une génération cible validée jusqu’à validation de la suivante. Après interruption, réconcilier l’état, reprendre depuis un point vérifié ou recréer le candidat selon l’état du cliché, de la base et de la cible.
- Mesurer l’interruption réelle de la dernière transaction réussie sur la source à la première transaction réussie sur la cible. Démontrer la cible de 4 à 5 minutes pour chaque profil retenu et respecter le budget fixé par l’opérateur. Reporter la bascule lorsque le parcours vérifié dépasse ce budget.

- Qualifier un P2V et un V2V avec installation et retrait de l’agent, accès et rôles du contrôleur, interruptions et reprise. Valider les bascules individuelles avant les bascules planifiées.

## Décisions de conception

- Le même moteur bloc couvre les sources physiques et virtuelles, sans pilote noyau supplémentaire ni dépendance obligatoire à l’hyperviseur source. Un adaptateur CBT natif est une option à qualifier séparément.
- ETW, l’allocation et les métadonnées NTFS fournissent des candidats pour la précopie expérimentale. Le balayage intégral reste requis pour la référence exacte tant que l’observation des écritures et sa continuité ne sont pas démontrées.
- La qualification commence par Windows Server 2025. Les versions 2022, 2019 et 2016, les autres géométries et les profils applicatifs multivolumes nécessitent leurs propres preuves. [Critères et décision de livraison](docs/windows-p2v-rd.md#critères-impératifs)

## État de la qualification au 30 décembre 2026

- **Acquis sur banc isolé :** égalité complète des images de données et système, import et démarrage Windows isolé, contrôleur LVM-thin avec vérification avant démarrage, parcours SQLite avec coupure mesurée sous 5 minutes sans CBT, et retour arrière `isolate_target` validé avec conservation du volume cible et de la preuve.
- **CBT ETW :** `qualified=false`, `complete=false` ; démonstration de l'échec ETW seul sur 7 blocs, couverture 28/28 avec allocation NTFS, rejet de la continuité après interruption du collecteur et après redémarrage, scan intégral obligatoire et vérifié en repli. Une nouvelle campagne matrice exige un volume de sortie d'au moins 25 Gio libres.
- **Restant pour le pilote :** validation avec l'application métier réelle choisie par l'opérateur, mesure de la coupure sur ce profil, et répétition des contrôles après démarrage sur la cible.
