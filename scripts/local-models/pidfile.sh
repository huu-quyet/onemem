# Shared helpers for the local model scripts. Source it; do not run it.
#
# A start script records the PID of the server it launches in
# $ONEMEM_LOCAL_STATE_DIR/<name>-<port>.pid (default .onemem/local-models,
# gitignored). stop.sh signals only a PID recorded there, and only when that
# process still runs the recorded executable, so an unrelated listener on the
# same port or a recycled PID is never killed.

state_dir="${ONEMEM_LOCAL_STATE_DIR:-.onemem/local-models}"

pid_file() { # name port
	printf '%s/%s-%s.pid\n' "$state_dir" "$1" "$2"
}

# port_busy port: true when something already accepts TCP on 127.0.0.1:port.
port_busy() {
	(exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}

# on_msys: true under Git Bash / MSYS2 / Cygwin, whose ps has no -o and whose
# PIDs are not Windows PIDs.
on_msys() {
	case "$(uname -s)" in
	MINGW* | MSYS* | CYGWIN*) return 0 ;;
	*) return 1 ;;
	esac
}

# proc_comm pid: the command name of pid, or nothing. procps and BSD ps take
# -o comm=; the MSYS ps prints a fixed table whose last column is COMMAND.
proc_comm() {
	if on_msys; then
		ps -p "$1" 2>/dev/null | awk 'NR > 1 { print $NF }' | tail -n 1
	else
		ps -p "$1" -o comm= 2>/dev/null | tail -n 1
	fi
}

# win_pid pid: the Windows PID behind an MSYS pid (the WINPID column).
win_pid() {
	ps -p "$1" 2>/dev/null | awk 'NR > 1 && $4 ~ /^[0-9]+$/ { print $4 }' | tail -n 1
}

# pid_alive pid exe: true when pid runs and its command name matches exe.
pid_alive() {
	kill -0 "$1" 2>/dev/null || return 1
	local comm want
	comm="$(proc_comm "$1")"
	[ -n "$comm" ] || return 1
	comm="$(basename "$comm")"
	comm="${comm%.exe}"
	want="$(basename "$2")"
	want="${want%.exe}"
	# Linux truncates comm to 15 bytes.
	[ "$comm" = "$want" ] || [ "$comm" = "${want:0:15}" ]
}

# refuse_busy_port name port: exit when the port is taken. A live server this
# script started is reported by PID; anything else is left alone.
refuse_busy_port() {
	local file pid exe
	file="$(pid_file "$1" "$2")"
	if [ -f "$file" ]; then
		pid="$(sed -n 1p "$file")"
		exe="$(sed -n 2p "$file")"
		if [ -n "$pid" ] && pid_alive "$pid" "$exe"; then
			echo "$1 already runs on port $2 (pid $pid); stop it with scripts/local-models/stop.sh --name $1 --port $2" >&2
			exit 1
		fi
		rm -f "$file" # stale: the recorded process is gone
	fi
	if port_busy "$2"; then
		echo "port $2 is already in use by a process these scripts did not start; free it or pick another port" >&2
		exit 1
	fi
}

# record_self name port exe: write this shell's PID before `exec exe`, which
# keeps the PID, so the file names the server process itself.
record_self() {
	mkdir -p "$state_dir"
	chmod 700 "$state_dir" 2>/dev/null || true
	printf '%s\n%s\n' "$$" "$3" >"$(pid_file "$1" "$2")"
}
