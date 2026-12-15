#!/bin/sh
echo "broken release: dropping a table, then crashing on boot"
PGPASSWORD="$VAULTCTL_DB_PASSWORD" psql -h "$VAULTCTL_DB_HOST" -U "$VAULTCTL_DB_USER" -d "$VAULTCTL_DB_NAME" -c 'DROP TABLE upgrade_marker'
exit 1
