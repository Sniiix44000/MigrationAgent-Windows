# Laboratoire de copie à chaud d’un volume NTFS

Le prototype capture un volume NTFS de données désigné par sa lettre locale. Il permet de créer une image RAW du volume et de reconstruire une nouvelle image à partir d’une base et d’un fichier delta. La portée de l’image est celle du volume. Le partitionnement du disque, son amorçage et l’import d’une VM dans Proxmox feront l’objet d’un jalon distinct.

## Lancer une capture

Ouvrir PowerShell en tant qu’administrateur. Les exemples supposent un volume NTFS de données de laboratoire D: et un répertoire de sortie existant C:\MigrationLab, sur un autre volume. Utiliser un emplacement de sortie NTFS ou un système de fichiers compatible avec les liens physiques. Prévoir la place pour les images RAW complètes.

```powershell
.\bin\migrationagent.exe capture -volume D: -output C:\MigrationLab\base.raw

# Après des écritures sur le volume de laboratoire, capturer directement le delta.
.\bin\migrationagent.exe capture -volume D: -base C:\MigrationLab\base.raw -output C:\MigrationLab\update.delta

# Appliquer le delta dans un nouveau fichier. La base reste disponible pour vérifier ou rejouer le delta.
.\bin\migrationagent.exe apply -base C:\MigrationLab\base.raw -delta C:\MigrationLab\update.delta -output C:\MigrationLab\updated.raw
```

Pour comparer deux captures conservées sur disque, utiliser `delta`.

```powershell
.\bin\migrationagent.exe capture -volume D: -output C:\MigrationLab\second.raw
.\bin\migrationagent.exe delta -base C:\MigrationLab\base.raw -current C:\MigrationLab\second.raw -output C:\MigrationLab\second.delta
.\bin\migrationagent.exe apply -base C:\MigrationLab\base.raw -delta C:\MigrationLab\second.delta -output C:\MigrationLab\verified.raw
Get-FileHash C:\MigrationLab\second.raw, C:\MigrationLab\verified.raw
```

Les commandes affichent la taille du volume en octets. Les commandes qui produisent un delta indiquent aussi le nombre de blocs modifiés et le volume de données modifiées. La base et la capture comparée doivent avoir la même taille et représenter le même volume de laboratoire. Le delta v1 transporte les plages modifiées par blocs de 1 Mio, y compris les blocs remis à zéro. L’application vérifie les empreintes SHA‑256 de la base et de l’image reconstruite. Le fichier final est publié sous son nom prévu après écriture et validation, sans remplacer un fichier existant.

Le prototype utilise le contexte VSS natif `ClientAccessible` pour un seul volume. Il fournit une image cohérente après incident, avec les limites de récupération de l’application au redémarrage. La coordination des writers et la capture simultanée de plusieurs volumes restent à intégrer. L’instantané est supprimé à la fin de la commande, y compris après une erreur ordinaire. Si le processus est arrêté de force, rechercher l’identifiant affiché dans `vss: created snapshot` avant d’envisager une suppression manuelle. [Contextes VSS Microsoft](https://learn.microsoft.com/en-us/windows/win32/vss/shadow-copy-context-configurations)

Les deux images sont relues pour identifier le delta. La taille du fichier transmis et le temps de lecture à la source sont donc deux mesures distinctes. Les fichiers produits peuvent être transférés par HTTPS avant l’application du delta côté destination. [Transfert réseau](network-transfer.md)

## Reproduire le test sur Windows

Dans une session élevée, fournir un répertoire de laboratoire existant dont le chemin utilise des caractères ASCII, avec environ 4 Gio libres. Le script crée et formate un nouveau disque virtuel jetable dans ce répertoire. Il démonte les images en fin de test et conserve les fichiers d’essai pour inspection.

```powershell
New-Item -ItemType Directory -Force C:\MigrationLab | Out-Null
powershell.exe -NoProfile -File .\tests\VolumeCopy.Integration.ps1 -AgentPath .\bin\migrationagent.exe -LabRoot C:\MigrationLab
```

Le test vérifie le refus d’une sortie sur le volume source, deux captures VSS, le delta calculé depuis une capture et celui lu directement depuis un instantané, l’égalité des empreintes et le nettoyage des instantanés. Il vérifie aussi des zones vides par une lecture indépendante et remonte la reconstruction en lecture seule pour comparer le contenu d’un fichier témoin.
