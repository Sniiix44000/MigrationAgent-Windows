# Installer le contrôleur MigrationAgent

Cette procédure installe le contrôleur Web sur un serveur Linux utilisant systemd. Le script fourni configure le service, TLS, PostgreSQL local (ou une base existante), les adaptateurs et la clé de chiffrement des profils Windows.

## Prérequis

- Un serveur Debian ou Ubuntu récent, avec systemd, accès administrateur et réseau stable.
- Un binaire Linux `migrationcontroller` compilé pour l’architecture du serveur. Le script ne compile pas le programme.
- Un nom DNS ou une adresse IP stable pour accéder au contrôleur. Le script peut générer un certificat TLS autosigné avec ce nom, ou utiliser un certificat et une clé fournis par votre organisation.
- Le fichier de configuration des adaptateurs (`hooks.json`) pour exécuter les opérations de migration. Sans configuration d’adaptateur, le script crée `{}` : le service peut démarrer, mais les opérations nécessitant un adaptateur ne seront pas configurées.
- Une base PostgreSQL existante, ou l’accès aux dépôts Debian/Ubuntu pour installer PostgreSQL localement.

Le script nécessite `flock`, `openssl` et `systemctl`. Sur une première installation, les paquets PostgreSQL sont installés automatiquement sur Debian/Ubuntu si aucune URL de base n’est fournie.

## Préparer le paquet d’installation

Le script pose les questions de première installation et configure le serveur. Il faut toutefois lui fournir le binaire Linux du contrôleur et les éléments propres à votre site. Placez dans un même répertoire de livraison :

```text
migrationcontroller
install-controller.sh
hooks.json
windows-deployment-hook.py       (si utilisé par vos adaptateurs)
proxmox-disk-hook.py             (si utilisé par vos adaptateurs)
windows-replication-hook.py      (si utilisé par vos adaptateurs)
```

Lancez l’installation avec une seule commande :

```bash
sudo bash install-controller.sh
```

Le terminal vous demande l’adresse HTTPS publique, puis si vous souhaitez fournir un certificat TLS existant. Répondez non pour faire générer un certificat autosigné RSA 3072 bits, valable 825 jours, avec le nom DNS ou l’adresse IP indiqué dans l’extension SAN. Le certificat et sa clé sont installés dans `/etc/migrationcontroller/tls.crt` et `tls.key`. La clé privée reste accessible uniquement à root et au service. Le certificat autosigné est également configuré comme certificat de confiance transmis lors de l’enrôlement des agents.

Le terminal demande ensuite le chemin du fichier `hooks.json`, le type de base PostgreSQL et le mot de passe administrateur. Les mots de passe sont saisis sans affichage. Si le mot de passe administrateur est laissé vide, le script en génère un aléatoire et l’enregistre dans le fichier de configuration réservé au service et à root. Si vous fournissez un certificat existant, il doit être lisible et correspondre à sa clé. Si vous choisissez une base locale, le script installe PostgreSQL sur Debian/Ubuntu au besoin et crée la base dédiée. Si vous choisissez une base externe, il demande son URL PostgreSQL. Laisser le chemin `hooks.json` vide crée une configuration vide à compléter après installation ; les adaptateurs nécessaires aux opérations doivent être configurés pour que ces opérations fonctionnent.

Un certificat autosigné chiffre la connexion, mais les navigateurs et les machines clientes ne le reconnaissent pas automatiquement. Faites approuver le certificat public `/etc/migrationcontroller/tls.crt` sur les postes opérateurs et configurez les agents pour qu’ils fassent confiance à ce certificat avant leur premier accès. L’URL utilisée doit correspondre au nom DNS ou à l’adresse IP inscrite dans le SAN du certificat.

Le script demande les informations lors d’une installation interactive. Pour l’automatisation sans terminal, les variables `MIGRATION_CONTROLLER_TLS_CERT`, `MIGRATION_CONTROLLER_TLS_KEY`, `MIGRATION_CONTROLLER_AGENT_ORIGIN`, `MIGRATION_CONTROLLER_HOOKS_FILE`, `MIGRATION_CONTROLLER_DATABASE_URL` et `MIGRATION_CONTROLLER_PASSWORD_ADMIN` restent disponibles. Les rôles `OBSERVE`, `DEPLOY`, `REPLICATE` et `CUTOVER` peuvent aussi être configurés par variables, avec des mots de passe distincts d’au moins 16 caractères.

Le script crée l’utilisateur système `migrationcontroller`, installe le binaire sous `/usr/local/libexec/migrationcontroller`, la configuration sous `/etc/migrationcontroller` et les données de service sous `/var/lib/migrationcontroller`. Le port par défaut est TCP 8443, sur toutes les interfaces. Ouvrez ce port uniquement aux réseaux nécessaires, ou adaptez `MIGRATION_CONTROLLER_LISTEN` avant l’installation (par exemple `10.0.0.20:8443`).

## Vérifier le service

```bash
sudo systemctl status migrationcontroller.service
sudo journalctl -u migrationcontroller.service -n 100 --no-pager
sudo ss -ltnp | grep 8443
```

Depuis un poste autorisé où le certificat est approuvé, vérifiez que l’interface HTTPS répond :

```bash
curl --fail --show-error https://migration.example.net:8443/
```

Les agents doivent utiliser le même nom DNS et le port exposé. Le certificat présenté par le contrôleur doit être approuvé par les clients. La configuration des adaptateurs est à vérifier dans `/etc/migrationcontroller/hooks.json`.

## Fichiers et secrets

| Chemin | Contenu |
| --- | --- |
| `/etc/migrationcontroller/controller.env` | URL PostgreSQL, mots de passe des rôles, origine HTTPS et adresse d’écoute |
| `/etc/migrationcontroller/tls.crt`, `tls.key` | Certificat et clé TLS du service (clé privée protégée) |
| `/etc/migrationcontroller/hooks.json` | Configuration des commandes/adaptateurs de migration |
| `/etc/migrationcontroller/windows-profiles.key` | Clé générée pour chiffrer les identifiants des profils hyperviseur |
| `/etc/migrationcontroller/local-db.password` | Secret du rôle PostgreSQL local, si la base locale a été créée |
| `/var/lib/migrationcontroller` | Répertoire de travail du service |

La clé `windows-profiles.key` et la base sont indispensables pour conserver l’accès aux profils et aux migrations. Sauvegardez-les avec des contrôles d’accès stricts. Sauvegardez aussi `controller.env`, `hooks.json` et les fichiers TLS selon la politique de reprise de votre site. Une restauration doit préserver la clé de profils et la base correspondantes.

## Mise à jour

1. Préparez le nouveau binaire Linux `migrationcontroller` dans le répertoire de livraison du script.
2. Gardez les fichiers TLS et les adaptateurs existants sur le serveur. Le script refuse de remplacer la configuration existante si ses fichiers essentiels sont absents.
3. Relancez `sudo bash ./install-controller.sh` depuis le répertoire de livraison.
4. Vérifiez le service et les journaux avec les commandes de la section précédente.

La mise à jour conserve les paramètres, certificats, adaptateurs, base et données existants. Pour changer ces éléments, modifiez-les séparément dans `/etc/migrationcontroller`, puis redémarrez le service. Le script redémarre le contrôleur après installation.

## Diagnostic et arrêt

```bash
sudo journalctl -u migrationcontroller.service --since today --no-pager
sudo systemctl restart migrationcontroller.service
sudo systemctl stop migrationcontroller.service
```

En cas d’échec au démarrage, vérifiez d’abord que le certificat et la clé sont lisibles et correspondent, que PostgreSQL répond, que `hooks.json` contient un JSON valide et que les mots de passe configurés respectent les contraintes. Les erreurs de démarrage ne doivent pas conduire à publier `controller.env` ou la clé privée dans un ticket ou un journal partagé.

## Retrait

Le script ne fournit pas de commande de désinstallation. Pour retirer le service, arrêtez-le et désactivez-le avec systemd, puis sauvegardez ou supprimez explicitement la base, `/etc/migrationcontroller` et `/var/lib/migrationcontroller` selon votre politique de conservation. Ces répertoires contiennent des secrets et l’état des migrations.

## Références

- [Interface et opérations du contrôleur](controller-web.md)
- [Architecture et état des fonctionnalités](architecture.md)
- Script d’installation : `scripts/install-controller.sh`
