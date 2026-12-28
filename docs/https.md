# HTTPS, firewall and domain

Optional: on a home network the program works without any of this.

## nginx and firewall

`deploy/nginx.conf` puts nginx with HTTPS in front of the program. Debian/Ubuntu, as root, in the `deploy` directory:

```sh
apt install nginx ufw
mkdir -p /etc/nginx/must-monitor
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 -subj "/CN=must-monitor" \
  -addext "subjectAltName=IP:192.168.0.10,DNS:$(hostname),DNS:$(hostname).local" \
  -keyout /etc/nginx/must-monitor/key.pem -out /etc/nginx/must-monitor/cert.pem   # this computer's address
cp nginx.conf /etc/nginx/sites-available/must-monitor
ln -s ../sites-available/must-monitor /etc/nginx/sites-enabled/ && rm -f /etc/nginx/sites-enabled/default
echo 'MUST_MONITOR_ARGS="-listen 127.0.0.1:8080"' >> /etc/default/must-monitor
nginx -t && systemctl reload nginx && systemctl restart must-monitor
ufw allow 22/tcp && ufw allow 80/tcp && ufw allow 443/tcp && ufw enable
```

The certificate is self-signed, so each browser warns once.

## Own domain

The name is set in one place on the computer, `/etc/default/must-monitor`:

```sh
MUST_MONITOR_ARGS="-listen 127.0.0.1:8080 -host must.example.com"
```

Several names: comma-separated, without spaces (`-host must.example.com,other.example.com`). Apply with `sudo systemctl restart must-monitor`. Without it the page opens, but login is refused with "open the dashboard by IP address or a local name". IP addresses and local names always work.

nginx needs no change for a new name: it accepts any (`default_server`) and the program decides. Only if the same nginx serves other sites, add `server_name must.example.com;` to its `server` blocks.

| File | What is in it |
|---|---|
| `/etc/default/must-monitor` | allowed names, listen address |
| `/etc/nginx/sites-available/must-monitor` | ports, certificate paths, redirects, login rate limit (from `nginx.conf`) |
| `/etc/nginx/conf.d/cloudflare-realip.conf` | Cloudflare's address ranges |
| `/etc/nginx/must-monitor/` | self-signed certificate and key |

## Through Cloudflare

Set a password for the whole site first: the dashboard becomes reachable from the internet.

1. Router: forward external TCP 8443 to port 8443 of this computer, and allow it: `ufw allow 8443/tcp`. Do not forward 22.
2. DNS: an `A` record for the name with your external IP, **Proxied**. If the IP changes, the record must be updated.
3. Rules → Origin Rules: hostname equals the name → destination port, rewrite to `8443`.
4. SSL/TLS: mode **Full** (not strict: the certificate is self-signed; not Flexible).
5. On the computer: allow the name with `-host` as above, then `cp cloudflare-realip.conf /etc/nginx/conf.d/ && nginx -t && systemctl reload nginx`, so that login limits see the visitors' addresses instead of Cloudflare's.
