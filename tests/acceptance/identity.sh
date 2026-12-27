#!/bin/bash
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=192.0.2.1 \
    -addext subjectAltName=IP:192.0.2.1 -keyout test.key -out test.crt 2>/dev/null
for ns in c1 c2 c3; do
    openssl rand -hex 16 >"$ns.secret"
    hash=$(openssl passwd -6 -stdin <"$ns.secret")
    echo "$ns:*:$hash" >>passwd
done
