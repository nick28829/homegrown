#!/bin/sh
set -e
if [ "$1" = configure ]; then
	systemctl daemon-reload || true
	# Connections stay up while the agent restarts.
	if systemctl is-active --quiet homegrown; then
		systemctl restart homegrown
	fi
fi
