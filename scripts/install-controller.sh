#!/usr/bin/env bash
set -euo pipefail
umask 077

die() { printf '[CONTROLLER_INSTALL_FAILED] %s\n' "$*" >&2; exit 1; }
step() { printf '[%s] %s\n' "$1" "$2"; }

if [[ ${1:-} == --help ]]; then
    cat <<'EOF'
sudo bash install-controller.sh

Place the migrationcontroller Linux binary alongside this script, then run it
with sudo. On first installation it interactively asks for TLS files or creates
a self-signed certificate, public HTTPS address, adapter configuration, database
choice and administrator password.
On upgrades, the existing environment, TLS files, hooks, database and jobs are preserved.
EOF
    exit 0
fi

[[ $# == 0 ]] || die "Exécuter le script sans argument, ou utiliser --help."
[[ $EUID == 0 ]] || die "Exécuter le script avec sudo."
command -v systemctl >/dev/null && [[ -d /run/systemd/system ]] || die "Le système doit utiliser systemd."
command -v flock >/dev/null || die "Installer flock (util-linux)."
exec 9>/run/lock/migrationcontroller-install.lock
flock -n 9 || die "Une installation du contrôleur est déjà en cours."

source_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
source_binary="$source_dir/migrationcontroller"
[[ -x $source_binary ]] || die "Placer le binaire Linux migrationcontroller à côté du script."

config=/etc/migrationcontroller
program=/usr/local/libexec/migrationcontroller
runtime=/var/lib/migrationcontroller
unit=/etc/systemd/system/migrationcontroller.service
settings="$config/controller.env"
service_user=migrationcontroller
cert=${MIGRATION_CONTROLLER_TLS_CERT:-"$source_dir/tls.crt"}
key=${MIGRATION_CONTROLLER_TLS_KEY:-"$source_dir/tls.key"}
origin=${MIGRATION_CONTROLLER_AGENT_ORIGIN:-}
hooks_source=${MIGRATION_CONTROLLER_HOOKS_FILE:-}
database_url=${MIGRATION_CONTROLLER_DATABASE_URL:-}
admin_password=${MIGRATION_CONTROLLER_PASSWORD_ADMIN:-}
self_signed=0
if [[ -e $settings ]]; then
    [[ -s $settings && -f $config/tls.crt && -f $config/tls.key ]] || die "Configuration existante incomplète; aucun fichier n'a été remplacé."
    [[ -f $config/hooks.json ]] || die "Configuration des adaptateurs absente; aucun fichier n'a été remplacé."
else
    if [[ -t 0 ]]; then
        if [[ -z $origin ]]; then read -r -p 'Adresse HTTPS publique du contrôleur (ex. https://migration.example.net) : ' origin; fi
        if [[ ! -r $cert || ! -r $key ]]; then
            read -r -p 'Fournir un certificat TLS existant ? [o/N] : ' use_existing_tls
            if [[ ${use_existing_tls,,} == o || ${use_existing_tls,,} == oui || ${use_existing_tls,,} == y || ${use_existing_tls,,} == yes ]]; then
                read -r -p 'Chemin du certificat TLS (PEM) : ' cert
                read -r -p 'Chemin de la clé privée TLS (PEM) : ' key
            else
                cert=''
                key=''
                self_signed=1
                origin_host=${origin#https://}
                origin_host=${origin_host%%/*}
                if [[ $origin_host == \[*\]* ]]; then
                    cert_name=${origin_host#\[}
                    cert_name=${cert_name%%\]*}
                else
                    cert_name=${origin_host%%:*}
                fi
                read -r -p "Nom DNS ou adresse IP du contrôleur [${cert_name}] : " cert_name_input
                cert_name=${cert_name_input:-$cert_name}
                [[ $cert_name =~ ^[A-Za-z0-9.*:_-]+$ ]] || die "Nom DNS ou adresse IP invalide pour le certificat."
            fi
        fi
        if [[ -z $hooks_source ]]; then
            read -r -p 'Chemin du fichier hooks.json (laisser vide pour configuration manuelle ultérieure) : ' hooks_source
        fi
        if [[ -z $database_url ]]; then
            read -r -p 'Base PostgreSQL locale dédiée ? [O/n] : ' local_db
            if [[ ${local_db,,} == n || ${local_db,,} == non ]]; then
                read -r -s -p 'URL PostgreSQL (DSN) : ' database_url
                printf '\n'
                [[ -n $database_url ]] || die "Une URL PostgreSQL est nécessaire si vous choisissez une base externe."
            fi
        fi
        if [[ -z $admin_password ]]; then
            read -r -s -p 'Mot de passe administrateur (16 caractères minimum, vide = génération automatique) : ' admin_password
            printf '\n'
            if [[ -n $admin_password ]]; then
                read -r -s -p 'Confirmer le mot de passe administrateur : ' admin_password_confirm
                printf '\n'
                [[ $admin_password == "$admin_password_confirm" ]] || die "Les mots de passe administrateur ne correspondent pas."
            fi
        fi
    fi
    [[ $origin == https://?* ]] || die "Renseigner MIGRATION_CONTROLLER_AGENT_ORIGIN avec l'adresse HTTPS du contrôleur."
    command -v openssl >/dev/null || die "OpenSSL est nécessaire pour préparer les secrets de service."
    if [[ $self_signed == 1 ]]; then
        cert_tmpdir=$(mktemp -d)
        trap 'rm -rf -- "$cert_tmpdir"' EXIT
        cert="$cert_tmpdir/tls.crt"
        key="$cert_tmpdir/tls.key"
        if [[ $cert_name == *:* || $cert_name =~ ^[0-9.]+$ ]]; then san="IP:$cert_name"; else san="DNS:$cert_name"; fi
        openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 825 \
            -subj "/CN=$cert_name" -addext "subjectAltName=$san" \
            -keyout "$key" -out "$cert" >/dev/null 2>&1 || die "Impossible de générer le certificat autosigné."
        chmod 0600 "$key"
    else
        [[ -f $cert && -f $key ]] || die "Fournir le certificat et la clé TLS du site."
        openssl x509 -in "$cert" -noout >/dev/null
        openssl pkey -in "$key" -passin pass: -noout >/dev/null
        cert_public=$(openssl x509 -in "$cert" -noout -pubkey)
        key_public=$(openssl pkey -in "$key" -passin pass: -pubout)
        [[ $cert_public == "$key_public" ]] || die "Le certificat et la clé TLS ne correspondent pas."
    fi
fi

env_entry() {
    local key=$1 value=$2
    [[ $value != *$'\n'* && $value != *$'\r'* ]] || die "Valeur multiligne interdite pour $key."
    value=${value//\\/\\\\}
    value=${value//\"/\\\"}
    printf '%s="%s"\n' "$key" "$value"
}

if [[ ! -e $settings ]]; then
step CONTROLLER_FILES "Préparation du compte de service et des répertoires."
if ! id "$service_user" >/dev/null 2>&1; then
    useradd --system --user-group --home-dir "$runtime" --shell /usr/sbin/nologin "$service_user"
fi
service_group=$(id -gn "$service_user")
install -d -m 0750 -o root -g "$service_group" "$config"
install -d -m 0755 -o root -g root "$program"
install -d -m 0750 -o "$service_user" -g "$service_group" "$runtime"

if [[ ! -e $settings ]]; then
    if [[ -z $database_url ]]; then
        step CONTROLLER_DATABASE "Configuration d’une base PostgreSQL locale dédiée."
        if ! command -v psql >/dev/null || ! id postgres >/dev/null 2>&1; then
            command -v apt-get >/dev/null || die "Fournir une base PostgreSQL existante ou utiliser Debian/Ubuntu."
            apt-get update
            DEBIAN_FRONTEND=noninteractive apt-get install -y postgresql
        fi
        systemctl start postgresql
        password_file="$config/local-db.password"
        if [[ ! -f $password_file ]]; then
            openssl rand -hex 32 > "$password_file"
        fi
        database_password=$(<"$password_file")
        [[ $database_password =~ ^[0-9a-f]{64}$ ]] || die "Le secret PostgreSQL local est invalide."
        {
            printf "SELECT 'CREATE ROLE migrationcontroller LOGIN PASSWORD ''%s''' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'migrationcontroller')\n" "$database_password"
            printf '\\gexec\n'
            printf "SELECT 'CREATE DATABASE migrationcontroller OWNER migrationcontroller' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'migrationcontroller')\n"
            printf '\\gexec\n'
        } | runuser -u postgres -- psql --no-psqlrc --quiet --set=ON_ERROR_STOP=1 --dbname=postgres
        database_url="postgresql://migrationcontroller:$database_password@127.0.0.1/migrationcontroller?sslmode=disable"
    fi
    admin_password=${admin_password:-$(openssl rand -hex 24)}
    [[ ${#admin_password} -ge 16 ]] || die "Le mot de passe administrateur doit avoir au moins 16 caractères."
    install -m 0640 -o root -g "$service_group" "$cert" "$config/tls.crt"
    install -m 0640 -o root -g "$service_group" "$key" "$config/tls.key"
    {
        env_entry MIGRATION_CONTROLLER_DATABASE_URL "$database_url"
        env_entry MIGRATION_CONTROLLER_PASSWORD_ADMIN "$admin_password"
        env_entry MIGRATION_CONTROLLER_AGENT_ORIGIN "$origin"
        env_entry MIGRATION_CONTROLLER_LISTEN "${MIGRATION_CONTROLLER_LISTEN:-0.0.0.0:8443}"
        if [[ $self_signed == 1 ]]; then env_entry MIGRATION_CONTROLLER_AGENT_TRUST_CERT "$config/tls.crt"; fi
    } > "$settings.new"
    mv -T -- "$settings.new" "$settings"
fi

if [[ ! -e $config/hooks.json ]]; then
    if [[ -n $hooks_source ]]; then
        [[ -f $hooks_source ]] || die "Le fichier d'adaptateurs indiqué est introuvable."
        install -m 0640 -o root -g "$service_group" "$hooks_source" "$config/hooks.json.new"
        mv -T -- "$config/hooks.json.new" "$config/hooks.json"
    else
        printf '{}\n' > "$config/hooks.json"
    fi
    chgrp "$service_group" "$config/hooks.json"
    chmod 0640 "$config/hooks.json"
fi

if [[ -f $source_dir/windows-deployment-hook.py ]]; then
    install -m 0755 "$source_dir/windows-deployment-hook.py" "$program/windows-deployment-hook.py"
fi

restart_pending="$program/.restart-pending"
profile_key="$config/windows-profiles.key"
if [[ ! -e $profile_key ]]; then
    command -v openssl >/dev/null || die "OpenSSL est nécessaire pour préparer la clé des profils Windows."
    openssl rand -base64 32 > "$profile_key.new"
    chgrp "$service_group" "$profile_key.new"
    chmod 0640 "$profile_key.new"
    mv -T -- "$profile_key.new" "$profile_key"
fi
profile_dropin="$unit.d/20-windows-profiles.conf"
if [[ ! -e $profile_dropin ]]; then
    install -d -m 0755 -o root -g root "$unit.d"
    cat > "$profile_dropin.new" <<'EOF'
[Service]
Environment=MIGRATION_CONTROLLER_WINDOWS_PROFILE_KEY_FILE=/etc/migrationcontroller/windows-profiles.key
EOF
    chmod 0644 "$profile_dropin.new"
    mv -T -- "$profile_dropin.new" "$profile_dropin"
    touch -- "$restart_pending"
fi
if ! cmp -s "$source_binary" "$program/migrationcontroller"; then
    install -m 0755 "$source_binary" "$program/migrationcontroller.new"
    touch -- "$restart_pending"
    mv -T -- "$program/migrationcontroller.new" "$program/migrationcontroller"
fi

if [[ ! -e $unit ]]; then
    cat > "$unit.new" <<'EOF'
[Unit]
Description=Contrôleur Web MigrationAgent
Wants=network-online.target
After=network-online.target postgresql.service

[Service]
User=migrationcontroller
WorkingDirectory=/var/lib/migrationcontroller
EnvironmentFile=/etc/migrationcontroller/controller.env
ExecStart=/usr/local/libexec/migrationcontroller/migrationcontroller -listen ${MIGRATION_CONTROLLER_LISTEN} -agent-origin ${MIGRATION_CONTROLLER_AGENT_ORIGIN} -agent-trust-cert ${MIGRATION_CONTROLLER_AGENT_TRUST_CERT} -tls-cert /etc/migrationcontroller/tls.crt -tls-key /etc/migrationcontroller/tls.key -hooks /etc/migrationcontroller/hooks.json
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
    chmod 0644 "$unit.new"
    mv -T -- "$unit.new" "$unit"
fi
systemctl daemon-reload

step CONTROLLER_START "Démarrage du contrôleur HTTPS."
systemctl enable migrationcontroller.service
if [[ -e $restart_pending ]]; then
    systemctl restart migrationcontroller.service
else
    systemctl start migrationcontroller.service
fi
sleep 2
systemctl is-active --quiet migrationcontroller.service || die "Consulter journalctl -u migrationcontroller.service."
rm -f -- "$restart_pending"
step CONTROLLER_READY "Contrôleur actif. Compte admin et configuration dans $settings (accès root)."
