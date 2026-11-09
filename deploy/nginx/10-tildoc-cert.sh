#!/bin/sh
# Generates a self-signed certificate on first start if none is mounted.
# Replace /etc/nginx/certs/{fullchain,privkey}.pem with real certificates
# (e.g. Let's Encrypt) for production.
set -eu
dir=/etc/nginx/certs
if [ ! -s "$dir/fullchain.pem" ] || [ ! -s "$dir/privkey.pem" ]; then
  mkdir -p "$dir"
  name="${TILDOC_SERVER_NAME:-localhost}"
  echo "tildoc: generating self-signed certificate for $name"
  openssl req -x509 -newkey rsa:3072 -sha256 -days 825 -nodes \
    -keyout "$dir/privkey.pem" -out "$dir/fullchain.pem" \
    -subj "/CN=$name" -addext "subjectAltName=DNS:$name,DNS:${TILDOC_OFFICE_SERVER_NAME:-office.localhost},DNS:${TILDOC_S3_SERVER_NAME:-s3.localhost},DNS:localhost,IP:127.0.0.1" 2>/dev/null
  chmod 600 "$dir/privkey.pem"
fi

# Client certificates: required as soon as a CA is provided, see
# docs/client-certificates.md. A directory with other files but no ca.pem is a
# mistake: stop rather than start without the gate.
ca=/etc/nginx/client-ca
inc=/etc/nginx/conf.d/client-cert.inc
inc_s3=/etc/nginx/conf.d/client-cert-s3.inc
: >"$inc"
: >"$inc_s3"
if [ -s "$ca/ca.pem" ]; then
  {
    echo "ssl_client_certificate $ca/ca.pem;"
    if [ -s "$ca/crl.pem" ]; then echo "ssl_crl $ca/crl.pem;"; fi
    echo "ssl_verify_client on;"
    echo "ssl_verify_depth 2;"
  } >"$inc"
  echo "tildoc: client certificates are required"
  if [ "${TILDOC_CLIENT_CERT_S3:-off}" = on ]; then
    cp "$inc" "$inc_s3"
    echo "tildoc: client certificates are required on the S3 port too"
  fi
elif [ -n "$(ls -A "$ca" 2>/dev/null | grep -v '^\.gitkeep$' || true)" ] || [ "${TILDOC_CLIENT_CERT_S3:-off}" = on ]; then
  echo "tildoc: client certificates are configured, but $ca/ca.pem is missing or empty" >&2
  exit 1
fi
