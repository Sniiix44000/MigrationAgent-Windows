# Objectifs et critères du pilote

- P2V et V2V Windows Server 2025 x64 vers Proxmox VE sur LVM-thin ; disque système GPT/UEFI non chiffré, secteurs logiques 512 octets, géométrie stable, C: NTFS. Contrôleur et récepteur sur site.
- Précopie pendant le fonctionnement de la source ; bascule autorisée par l'opérateur dans le budget d'interruption défini par serveur. Source retirée du trafic, écritures arrêtées avant capture finale.
- Réplication intègre et reprise après interruption : conserver une génération vérifiée, rejeter les identités/géométries incompatibles, vérifier la durabilité et le candidat indépendamment. CBT ETW désactivé tant que non qualifié.
- Réussir un P2V et un V2V avec comparaison d'intégrité du disque système, démarrage Windows isolé, contrôle applicatif, durée mesurée au point de contrôle client et retour avant ouverture des écritures cible. Pas de retour guidé après écritures de production sans réconciliation.
- Qualifier installation/désinstallation et contrôleur, accès et rôles, interruptions et reprise, bascules individuelles puis planifiées. Livrer tests, binaires et preuves correspondant à la même révision Git.
- Hors pilote initial : Windows Server 2022/2019/2016, VSS multivolume, BIOS/MBR, Secure Boot, BitLocker, autres géométries et destinations.

Critères détaillés : [architecture](docs/architecture.md#feuille-de-route-du-pilote) et [matrice R&D](docs/windows-p2v-rd.md#matrice-de-qualification).
