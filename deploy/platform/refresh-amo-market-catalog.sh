#!/bin/sh
set -eu

catalog_dir=${1:?catalog output directory required}
worker=${2:?Core worker container required}
network=${3:?Core backend network required}
umask 077
credentials=$(mktemp)
snapshot=$(mktemp "$catalog_dir/.catalog.XXXXXXXX")
trap 'rm -f "$credentials" "$snapshot"' EXIT
docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$worker" |
    awk -F= '$1=="DATABASE_URL" || $1=="ENCRYPTION_KEYS" || $1=="ACTIVE_ENCRYPTION_KEY_VERSION" ||
        $1=="COMPANY_CRM_INSTALLATION_ID" || $1=="COMPANY_CRM_INTEGRATION_ID"' > "$credentials"
for name in DATABASE_URL ENCRYPTION_KEYS COMPANY_CRM_INSTALLATION_ID COMPANY_CRM_INTEGRATION_ID; do
    grep -q "^$name=." "$credentials"
done
image=$(docker inspect --format '{{.Image}}' "$worker")
docker run --rm --read-only --cap-drop ALL --security-opt no-new-privileges \
    --network "$network" --env-file "$credentials" --entrypoint /usr/local/bin/amo-market-catalog "$image" > "$snapshot"
test -s "$snapshot"
chmod 0644 "$snapshot"
mv -f "$snapshot" "$catalog_dir/catalog.json"
