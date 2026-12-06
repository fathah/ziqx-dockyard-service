# Runs only inside the disposable SSH test container. Caddy and OpenSSH are
# real. Emulate package services and Docker inventory without a host socket.
set -eu
mkdir -p /etc/caddy /usr/share/caddy /etc/systemd/system /var/lib/dockyard-desktop-setup
id -u caddy >/dev/null 2>&1 || useradd --system --user-group caddy
printf 'fixture welcome\n' > /usr/share/caddy/index.html
cat > /etc/caddy/Caddyfile <<'CADDY'
:80 {
    root * /usr/share/caddy
    file_server
}
CADDY
caddy start --adapter caddyfile --config /etc/caddy/Caddyfile >/tmp/caddy-test.log 2>&1
sed -i '1i Include /etc/ssh/sshd_config.d/*.conf' /etc/ssh/sshd_config
cat > /usr/bin/docker <<'TOOLS'
#!/bin/sh
case "$1 $2" in
    'compose version') echo 2.30.0 ;;
    'info --format') echo 27.0.0 ;;
    'ps --all') exit 0 ;;
    *) exit 1 ;;
esac
TOOLS
cat > /usr/bin/systemctl <<'SYSTEMCTL'
#!/bin/sh
case "$*" in
    'is-active --quiet caddy'|'is-active --quiet dockyard'|'daemon-reload'|'reload ssh'|'enable --now dockyard') exit 0 ;;
    *) exit 1 ;;
esac
SYSTEMCTL
chmod 0755 /usr/bin/docker /usr/bin/systemctl
