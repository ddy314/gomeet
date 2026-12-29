#!/bin/sh
# Usage on Ubuntu as root: ./install-server.sh ./gomeet-server
set -eu
binary=${1:?missing path to gomeet-server}
unit="$(dirname "$0")/gomeet.service"
install -d -m 0700 /etc/gomeet
install -m 0755 "$binary" /usr/local/bin/gomeet-server.new
mv /usr/local/bin/gomeet-server.new /usr/local/bin/gomeet-server
if [ ! -f /etc/gomeet/server.json ]; then
  /usr/local/bin/gomeet-server -init -identity /etc/gomeet/server.json
fi
install -m 0644 "$unit" /etc/systemd/system/gomeet.service
systemctl daemon-reload
systemctl enable gomeet.service
systemctl restart gomeet.service
systemctl is-active gomeet.service
