#!/usr/bin/env bash
# Stop a local model server that start-llama-server.sh or start-unsloth.sh
# started. It signals only the PID recorded in the PID file, and only while that
# PID still runs the recorded executable: a listener these scripts did not start
# and a recycled PID are never touched.
#
# usage: stop.sh [--name llama-server|unsloth] [--port N] [--timeout SECONDS]
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=pidfile.sh
. "$here/pidfile.sh"

name="llama-server"
port=""
timeout=10
while [ $# -gt 0 ]; do
	case "$1" in
	--name) name="${2:?--name needs a value}"; shift 2 ;;
	--port) port="${2:?--port needs a value}"; shift 2 ;;
	--timeout) timeout="${2:?--timeout needs a value}"; shift 2 ;;
	-h | --help) sed -n 2,7p "$0"; exit 0 ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done
case "$name" in
llama-server | unsloth) ;;
*) echo "--name must be llama-server or unsloth" >&2; exit 2 ;;
esac
if [ -z "$port" ]; then
	if [ "$name" = unsloth ]; then port=8888; else port=8081; fi
fi
case "$port$timeout" in
*[!0-9]*) echo "--port and --timeout must be integers" >&2; exit 2 ;;
esac

file="$(pid_file "$name" "$port")"
if [ ! -f "$file" ]; then
	echo "no $name started by these scripts on port $port ($file missing); nothing stopped"
	exit 0
fi
pid="$(sed -n 1p "$file")"
exe="$(sed -n 2p "$file")"
case "$pid" in
'' | *[!0-9]*) echo "malformed PID file $file; remove it by hand" >&2; exit 1 ;;
esac
if ! pid_alive "$pid" "$exe"; then
	echo "pid $pid from $file is not running $exe any more; removing the stale file"
	rm -f "$file"
	exit 0
fi

echo "stopping $name (pid $pid) on port $port"
if on_msys; then
	# A native Windows server ignores MSYS signals for its children: `unsloth run`
	# is unsloth.exe -> python -> python -> llama-server.exe, and signalling the
	# root alone leaves the GPU-holding llama-server behind. Stop the whole tree
	# by its Windows PID; console processes only stop when forced.
	wpid="$(win_pid "$pid")"
	case "$wpid" in
	'' | *[!0-9]*) echo "no Windows PID for pid $pid; stop it by hand" >&2; exit 1 ;;
	esac
	taskkill //PID "$wpid" //T //F >/dev/null
	for _ in $(seq 1 "$timeout"); do
		if ! kill -0 "$pid" 2>/dev/null; then
			rm -f "$file"
			echo "stopped (process tree of Windows pid $wpid)"
			exit 0
		fi
		sleep 1
	done
	echo "pid $pid (Windows $wpid) still runs after ${timeout}s" >&2
	exit 1
fi
kill -TERM "$pid"
for _ in $(seq 1 "$timeout"); do
	if ! kill -0 "$pid" 2>/dev/null; then
		rm -f "$file"
		echo "stopped"
		exit 0
	fi
	sleep 1
done
echo "pid $pid ignored SIGTERM for ${timeout}s; sending SIGKILL" >&2
kill -KILL "$pid" 2>/dev/null || true
rm -f "$file"
