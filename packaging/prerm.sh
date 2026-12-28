#!/bin/sh
set -e
if [ "$1" = remove ]; then
	systemctl disable --now homegrown || true
	homegrown cleanup || true
fi
