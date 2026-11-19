# Envoyer une capture et ses deltas vers Linux

Le prototype transfère les fichiers RAW et les deltas à un récepteur HTTPS. Le récepteur stocke les fichiers vérifiés dans un répertoire de transit. L’import sur le stockage de l’hyperviseur se fait ensuite, depuis le nœud de destination.

## Démarrer le récepteur

Compiler le binaire pour Linux x64 depuis Windows PowerShell à la racine du dépôt.

```powershell
$env:GOOS = 'linux'
$env:GOARCH = 'amd64'
go build -o bin/migrationagent-linux ./cmd/migrationagent
Remove-Item Env:GOOS, Env:GOARCH
```

Sur la machine Linux de laboratoire, préparer un répertoire de transit dédié sur un système de fichiers prenant en charge les liens physiques. Exécuter un récepteur par répertoire. Fournir un certificat dont le nom correspond à l’adresse utilisée par le client, sa clé privée et la variable `MIGRATION_AGENT_TRANSFER_TOKEN`. Utiliser un jeton aléatoire différent des identifiants de l’hyperviseur et le transmettre séparément au poste Windows.

```bash
./migrationagent-linux receive \
  -listen lab-receiver.example:9443 \
  -dir /srv/migration-lab \
  -tls-cert /chemin/certificat.pem \
  -tls-key /chemin/cle-privee.pem
```

Sans `-listen`, le récepteur écoute uniquement sur `127.0.0.1:9443`. `-max-bytes` fixe la taille maximale par fichier. Choisir sa valeur en fonction de la place disponible et réserver de l’espace pour l’image reconstruite.

## Envoyer une image et un delta depuis Windows

Charger le même jeton dans l’environnement du poste Windows. Si le certificat est signé par une autorité interne, fournir son certificat public en PEM à `-ca`. Pour une autorité déjà approuvée par Windows, omettre cette option.

```powershell
.\bin\migrationagent.exe send -endpoint https://lab-receiver.example:9443 -ca C:\MigrationLab\ca.pem -file C:\MigrationLab\base.raw
.\bin\migrationagent.exe send -endpoint https://lab-receiver.example:9443 -ca C:\MigrationLab\ca.pem -file C:\MigrationLab\update.delta
```

Le reçu JSON indique l’empreinte SHA-256, la taille, l’octet de reprise et le nombre d’octets envoyés pendant cette exécution. Après une coupure, relancer la même commande avec le fichier intact. L’émetteur reprend à l’octet confirmé par le récepteur. Une fois la taille et le SHA-256 vérifiés, le récepteur publie le fichier sous `<sha256>.blob`. Un nouvel envoi du même fichier déjà publié ne renvoie aucun bloc.

## Reconstruire puis importer un disque de données de test

Sur Linux, utiliser les empreintes renvoyées pour sélectionner les deux fichiers reçus.

```bash
./migrationagent-linux apply \
  -base "/srv/migration-lab/${BASE_SHA256}.blob" \
  -delta "/srv/migration-lab/${DELTA_SHA256}.blob" \
  -output /srv/migration-lab/updated.raw
```

Sur un nœud Proxmox disposant de l’image reconstruite, l’étape suivante consiste à importer un nouveau disque dans une **VM de test arrêtée**. Choisir le VMID et un stockage acceptant les images disque. Pour un stockage de type LVM-thin, garder les fichiers RAW et delta dans le répertoire de transit côté fichiers et réserver le stockage LVM-thin au disque importé. [Administration du stockage Proxmox VE](https://pve.proxmox.com/pve-docs/pve-admin-guide.html)

```bash
qm disk import "$VMID_TEST" /srv/migration-lab/updated.raw "$STORAGE_ID"
```

L’image actuelle représente un volume NTFS de données. Une VM Windows amorçable exige aussi la reconstruction du disque système, de son partitionnement et de son démarrage. [Laboratoire de copie à chaud](volume-copy.md)
