#!/bin/sh
set -eu
# Credentials go to an ephemeral mc config, never arguments printed by set -x.
umask 077
export MC_CONFIG_DIR=/tmp/starway-mc
trap 'rm -rf /tmp/starway-mc' EXIT
mc alias set local http://127.0.0.1:19000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null
mc mb --ignore-existing local/starway-local >/dev/null
mc anonymous set none local/starway-local >/dev/null
mc admin user add local "$STORAGE_APP_USER" "$STORAGE_APP_PASSWORD" >/dev/null
mc admin policy create local starway-bucket /opt/starway/bucket-policy.json >/dev/null
mc admin policy attach local starway-bucket --user "$STORAGE_APP_USER" >/dev/null
printf 'Private bucket and scoped application user ready.\n'
