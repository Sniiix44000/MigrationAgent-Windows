#!/usr/bin/env bash
set -euo pipefail
umask 077

die() { printf '[CONTROLLER_INSTALL_FAILED] %s\n' "$*" >&2; exit 1; }
step() { printf '[%s] %s\n' "$1" "$2"; }

if [[ ${1:-} == --help ]]; then
    cat <<'EOF'
sudo bash install-controller.sh

Place the migrationcontroller Linux binary alongside this script.
On first installation, provide tls.crt and tls.key in the same directory or set
MIGRATION_CONTROLLER_TLS_CERT and MIGRATION_CONTROLLER_TLS_KEY.
Set MIGRATION_CONTROLLER_AGENT_ORIGIN to the HTTPS address used by the agents.
Set MIGRATION_CONTROLLER_DATABASE_URL to use an existing PostgreSQL database.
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

env_entry() {
    local key=$1 value=$2
    [[ $value != *$'\n'* && $value != *$'\r'* ]] || die "Valeur multiligne interdite pour $key."
    value=${value//\\/\\\\}
    value=${value//\"/\\\"}
    printf '%s="%s"\n' "$key" "$value"
}

if [[ ! -e $settings ]]; then
    cert=${MIGRATION_CONTROLLER_TLS_CERT:-"$source_dir/tls.crt"}
    key=${MIGRATION_CONTROLLER_TLS_KEY:-"$source_dir/tls.key"}
    origin=${MIGRATION_CONTROLLER_AGENT_ORIGIN:-}
    if [[ -t 0 ]]; then
        if [[ ! -r $cert ]]; then read -r -p 'Chemin du certificat TLS du site : ' cert; fi
        if [[ ! -r $key ]]; then read -r -p 'Chemin de la clé TLS du site : ' key; fi
        if [[ -z $origin ]]; then read -r -p 'Adresse HTTPS utilisée par les agents : ' origin; fi
    fi
    [[ -f $cert && -f $key ]] || die "Fournir le certificat et la clé TLS du site."
    [[ $origin == https://?* ]] || die "Renseigner MIGRATION_CONTROLLER_AGENT_ORIGIN avec l’adresse HTTPS du contrôleur."
    command -v openssl >/dev/null || die "OpenSSL est nécessaire pour préparer les secrets de service."
    openssl x509 -in "$cert" -noout >/dev/null
    openssl pkey -in "$key" -passin pass: -noout >/dev/null
    cert_public=$(openssl x509 -in "$cert" -noout -pubkey)
    key_public=$(openssl pkey -in "$key" -passin pass: -pubout)
    [[ $cert_public == "$key_public" ]] || die "Le certificat et la clé TLS ne correspondent pas."
fi

step CONTROLLER_FILES "Préparation du compte de service et des répertoires."
if ! id "$service_user" >/dev/null 2>&1; then
    useradd --system --user-group --home-dir "$runtime" --shell /usr/sbin/nologin "$service_user"
fi
service_group=$(id -gn "$service_user")
install -d -m 0750 -o root -g "$service_group" "$config"
install -d -m 0755 -o root -g root "$program"
install -d -m 0750 -o "$service_user" -g "$service_group" "$runtime"

if [[ ! -e $settings ]]; then
    database_url=${MIGRATION_CONTROLLER_DATABASE_URL:-}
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
    admin_password=${MIGRATION_CONTROLLER_PASSWORD_ADMIN:-$(openssl rand -hex 24)}
    [[ ${#admin_password} -ge 16 ]] || die "Le mot de passe administrateur doit avoir au moins 16 caractères."
    install -m 0640 -o root -g "$service_group" "$cert" "$config/tls.crt"
    install -m 0640 -o root -g "$service_group" "$key" "$config/tls.key"
    {
        env_entry MIGRATION_CONTROLLER_DATABASE_URL "$database_url"
        env_entry MIGRATION_CONTROLLER_PASSWORD_ADMIN "$admin_password"
        env_entry MIGRATION_CONTROLLER_AGENT_ORIGIN "$origin"
        env_entry MIGRATION_CONTROLLER_LISTEN "${MIGRATION_CONTROLLER_LISTEN:-0.0.0.0:8443}"
    } > "$settings.new"
    mv -T -- "$settings.new" "$settings"
fi

if [[ ! -e $config/hooks.json ]]; then
    printf '{}\n' > "$config/hooks.json"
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
ExecStart=/usr/local/libexec/migrationcontroller/migrationcontroller -listen ${MIGRATION_CONTROLLER_LISTEN} -agent-origin ${MIGRATION_CONTROLLER_AGENT_ORIGIN} -tls-cert /etc/migrationcontroller/tls.crt -tls-key /etc/migrationcontroller/tls.key -hooks /etc/migrationcontroller/hooks.json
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
