#!/bin/bash
set -eo pipefail

# The password files are read in this script as the postgres user (uid 70): the file must be readable (e.g. 0644, directory 0700).
for secret_file in /run/secrets/metadata_db_password /run/secrets/metadata_db_app_password; do
    if [ -f "$secret_file" ] && [ ! -r "$secret_file" ]; then
        echo "[metadata-db-init] Error: $secret_file is not readable by the postgres user (chmod 644 the file; keep its directory 0700)."
        exit 1
    fi
done

# Read password from secret file or environment
PASS=""
if [ -f /run/secrets/metadata_db_password ]; then
    PASS=$(cat /run/secrets/metadata_db_password | tr -d '\r\n')
elif [ -f /var/lib/qubesight/secrets/metadata_db_password ]; then
    PASS=$(cat /var/lib/qubesight/secrets/metadata_db_password | tr -d '\r\n')
elif [ -n "$POSTGRES_PASSWORD" ]; then
    PASS="$POSTGRES_PASSWORD"
fi

if [ -z "$PASS" ]; then
    echo "[metadata-db-init] Error: No password found in secrets or environment!"
    exit 1
fi

APP_PASS=""
if [ -f /run/secrets/metadata_db_app_password ]; then
    APP_PASS=$(cat /run/secrets/metadata_db_app_password | tr -d '\r\n')
elif [ -f /var/lib/qubesight/secrets/metadata_db_app_password ]; then
    APP_PASS=$(cat /var/lib/qubesight/secrets/metadata_db_app_password | tr -d '\r\n')
else
    APP_PASS="$PASS"
fi

DB_NAME="${POSTGRES_DB:-qubesight_metadata}"

echo "[metadata-db-init] Initializing database roles and permissions for ${DB_NAME}..."

# psql literal quoting keeps arbitrary passwords as data. Read them from the
# environment so they never appear in psql's process arguments or SQL source.
export QUBESIGHT_INIT_ADMIN_PASSWORD="$PASS"
export QUBESIGHT_INIT_APP_PASSWORD="$APP_PASS"
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$DB_NAME" <<-'EOSQL'
    \getenv qs_admin_password QUBESIGHT_INIT_ADMIN_PASSWORD
    \getenv qs_app_password QUBESIGHT_INIT_APP_PASSWORD
    SELECT 'CREATE ROLE qubesight_admin WITH LOGIN'
    WHERE NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'qubesight_admin') \gexec
    ALTER ROLE qubesight_admin WITH PASSWORD :'qs_admin_password';

    SELECT 'CREATE ROLE qubesight_app WITH LOGIN'
    WHERE NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'qubesight_app') \gexec
    ALTER ROLE qubesight_app WITH PASSWORD :'qs_app_password';

    -- 3. Grant schema permissions
    GRANT ALL ON SCHEMA public TO qubesight_admin;
    GRANT USAGE ON SCHEMA public TO qubesight_app;

    -- 4. Set Default Privileges so qubesight_app gets DML access on all future tables created by qubesight_admin
    ALTER DEFAULT PRIVILEGES FOR ROLE qubesight_admin IN SCHEMA public
        GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO qubesight_app;

    ALTER DEFAULT PRIVILEGES FOR ROLE qubesight_admin IN SCHEMA public
        GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO qubesight_app;

    -- 5. Existing tables and sequences (if any)
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO qubesight_app;
    GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO qubesight_app;
EOSQL

echo "[metadata-db-init] Database roles and permissions initialized successfully."
