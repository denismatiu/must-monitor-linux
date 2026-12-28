#!/bin/sh
# Installs or updates must-monitor as a systemd service. Run as root from the unpacked release,
# or from the repository after "make build".
set -eu

[ "$(id -u)" = 0 ] || { echo "run as root: sudo $0" >&2; exit 1; }
cd "$(dirname "$0")"
[ -f must-monitor ] || cd ..
[ -f must-monitor ] || { echo "must-monitor binary not found, build it first" >&2; exit 1; }
deploy=.
[ -d deploy ] && deploy=deploy

id must-monitor >/dev/null 2>&1 ||
    useradd --system --user-group --no-create-home --home-dir /var/lib/must-monitor --shell /usr/sbin/nologin must-monitor
# the group that owns serial ports: dialout on Debian/Ubuntu/Fedora, uucp on Arch
for g in dialout uucp; do
    if getent group "$g" >/dev/null; then usermod -aG "$g" must-monitor; fi
done

install -D -m 755 must-monitor /usr/local/bin/must-monitor
install -D -m 644 README.md /usr/local/share/doc/must-monitor/README.md
for f in docs/*.md; do install -D -m 644 "$f" "/usr/local/share/doc/must-monitor/$f"; done
install -D -m 644 "$deploy/must-monitor.service" /etc/systemd/system/must-monitor.service
install -D -m 644 "$deploy/70-must-monitor.rules" /etc/udev/rules.d/70-must-monitor.rules
udevadm control --reload || true
systemctl daemon-reload
systemctl enable must-monitor
systemctl restart must-monitor

if [ -e /usr/bin/brltty ] || [ -e /bin/brltty ]; then
    echo "Note: brltty (Braille displays) is installed and may take over CH340 cables."
    echo "If the inverter is not found and you don't use a Braille display: sudo apt remove brltty"
fi
echo "Done. Dashboard: http://localhost:8080/   Logs: journalctl -u must-monitor -f"
