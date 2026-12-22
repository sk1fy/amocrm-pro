#!/bin/sh
# Exercise the release include against loopback stubs with no published ports.
set -eu
cd "$(dirname "$0")/.."
docker run --rm -i --network none \
    -v "$PWD/deploy/platform/sona-ingress.conf.example:/etc/nginx/sona.conf:ro" \
    --entrypoint sh nginx:1.27-alpine -eu <<'CHECK'
cat >/etc/nginx/nginx.conf <<'CONF'
events {}
http {
    access_log off;
    error_log /dev/stderr crit;
    server {
        listen 127.0.0.1:8080;
        include /etc/nginx/sona.conf;
        location / { return 404; }
    }
    server {
        listen 127.0.0.1:18080;
        client_max_body_size 3m;
        location = /api/v1/external-widgets/sona_a5x/events {
            if ($http_authorization != "") { return 401; }
            if ($http_cookie != "") { return 401; }
            if ($http_origin != https://fixture-1.amocrm.test) { return 403; }
            if ($http_x_real_ip != 127.0.0.1) { return 403; }
            if ($request_method = OPTIONS) { return 204; }
            # Read the complete body before replying.
            proxy_pass http://127.0.0.1:18081;
        }
        location / { return 404; }
    }
    server {
        listen 127.0.0.1:18081;
        client_max_body_size 3m;
        return 202;
    }
}
CONF
nginx -t
nginx
cat >/tmp/probe <<'PROBE'
#!/bin/sh
printf '%s %s HTTP/1.1\r\nHost: core.test\r\nConnection: close\r\n' "$method" "$route"
printf 'Origin: https://fixture-1.amocrm.test\r\nX-Real-IP: 192.0.2.1\r\n'
printf 'Cookie: fake=1\r\nAuthorization: test\r\nContent-Length: %s\r\n\r\n' "$size"
if [ "$size" -le 2097152 ]; then head -c "$size" /dev/zero; fi
read -r protocol status reason
echo "$status" >/tmp/status
PROBE
chmod +x /tmp/probe
check() {
    : >/tmp/status
    method=$1 route=$2 size=$3 timeout 5 nc 127.0.0.1 8080 -e /tmp/probe
    status=$(cat /tmp/status)
    if [ "$status" != "$4" ]; then
        echo "$1 $2 ($3 bytes): expected $4, received $status" >&2
        exit 1
    fi
}
path=/api/v1/external-widgets/sona_a5x/events
check OPTIONS "$path" 0 204
check POST "$path" 2097152 202
check POST "$path" 2097153 413
check GET "$path" 0 405
check POST "$path/" 0 404
check POST /internal/platform/v1/external-widgets/sona_a5x/events 0 404
echo 'Sona nginx routing and 2 MiB limit passed'
CHECK
