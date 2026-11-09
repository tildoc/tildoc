# Client certificates

nginx can require a client certificate before anything reaches tildoc. It is a gate in front of the normal login: people still sign in afterwards. It is off until you provide a CA.

## Switch it on

Put the PEM certificate of your CA into `deploy/client-ca/` (never committed):

```
deploy/client-ca/ca.pem    required
deploy/client-ca/crl.pem   optional, revoked certificates
```

Then recreate nginx:

```
docker compose -f deploy/docker-compose.yml --env-file deploy/.env up -d --force-recreate nginx
```

To keep the files elsewhere, set `TILDOC_CLIENT_CA_DIR` in `deploy/.env`. If the directory has files but no `ca.pem`, nginx refuses to start, so a typo can't silently leave the gate open.

## What it covers

| | |
|---|---|
| Web UI, REST API, WebDAV | yes |
| Office server subdomain | yes |
| S3 (`s3.<domain>`) | only with `TILDOC_CLIENT_CERT_S3=on`, because not every S3 client can present a certificate |
| SFTP | no, it does not go through nginx |
| WOPI | not affected, it is internal to the compose network |

Public links and drop links need a certificate too while the gate is on.

## Check it

```
curl -k https://localhost:8443/api/v1/health                                   # 400
curl -k --cert client.pem --key client.key https://localhost:8443/api/v1/health
```

Changing `ca.pem` or `crl.pem` takes effect when nginx is recreated.
