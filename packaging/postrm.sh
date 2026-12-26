#!/bin/sh
set -e
systemctl daemon-reload || true
if [ "$1" = purge ]; then
	ip link del wg0 2>/dev/null || true
	rm -rf /var/lib/homegrown
fi
