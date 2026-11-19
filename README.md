# MigrationAgent-Windows

Agent source pour la migration P2V et V2V par réplication de blocs, indépendant de l’hyperviseur. Le premier jalon fournit une commande d’inventaire local et les interfaces Go de capture VSS et de lecture de blocs. L’inventaire interroge le fournisseur de stockage Windows en lecture seule.

## Prérequis et test

Cibles x64 : Windows Server 2016, 2019, 2022 et 2025 avec Windows PowerShell 5.1 et le fournisseur CIM Microsoft Storage. Utiliser Go 1.25.x pour reproduire le build. Un changement de version de Go doit conserver la compatibilité avec Server 2016. [Versions Windows prises en charge par Go](https://go.dev/wiki/MinimumRequirements#windows)

Dans PowerShell, à la racine du dépôt :

```powershell
go test ./...
go vet ./...
New-Item -ItemType Directory -Force bin | Out-Null
go build -o bin/migrationagent.exe ./cmd/migrationagent
.\bin\migrationagent.exe inventory
```

Pour le test d’intégration, lancer la dernière commande dans une session PowerShell élevée si le fournisseur CIM refuse l’accès. La commande retourne un objet JSON UTF-8 sur la sortie standard et écrit les erreurs sur la sortie d’erreur. Codes de sortie : 0 succès, 1 échec de collecte ou d’écriture, 2 usage incorrect. Les tests unitaires utilisent des données simulées et s’exécutent également sur les autres plateformes prises en charge par Go.

Sur **chacune** des quatre versions de Windows Server, comparer les trois collections à la sortie de `Get-Disk`, `Get-Partition` et `Get-Volume`. Vérifier un disque GPT avec partition EFI, un disque MBR si disponible, un volume sans lettre, un volume monté dans un dossier et les tailles de secteurs. Sur les machines qui en disposent, vérifier séparément les volumes dynamiques, les espaces de stockage et les configurations de cluster. Les résultats dépendent des objets et des associations exposés par le fournisseur Microsoft Storage.

## Arborescence

```text
cmd/migrationagent/   Commande inventory et tests de la CLI
internal/inventory/   Modèle JSON, collecteur CIM Windows et tests
internal/vss/         Contrat de création et de durée de vie des instantanés
internal/blockreader/ Contrat de lecture aléatoire en lecture seule
docs/                 Architecture et étude des références
```

[Architecture](docs/architecture.md) · [Étude de BackupZit et UrBackup](docs/references.md)
