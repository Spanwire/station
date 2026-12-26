#!/usr/bin/env bash
# Runs the role in a throwaway container with systemd, never on this machine, and checks what it left there. There is no Spanwire behind
# it: the station installs and keeps trying. With $STATION it is the station at that path, built from this checkout as a version above the
# one the role asks for; without, the released one.
#   ansible/tests/run.sh [debian:13|ubuntu:24.04] [root|worker|become]
# worker signs in as the ordinary user the station runs as, become signs in as root and becomes that user.
# Needs docker, and ansible-playbook with this collection and community.docker installed.
set -euo pipefail
export ANSIBLE_PIPELINING=1
cd "$(dirname "$0")"
base=${1:-debian:13}
user=${2:-root}
as=(-u "$user")
[ "$user" != become ] || { user=worker && as=(-u root --become --become-user worker); }
image=spanwire-station-role-test:${base//[:\/]/-}
work=$(mktemp -d)
box=
cleanup() {
  [ -z "$box" ] || docker rm -f "$box" > /dev/null
  rm -rf "$work"
}
trap cleanup EXIT

docker build -q --build-arg "BASE=$base" -t "$image" container > /dev/null
box=$(docker run -d --cap-add SYS_ADMIN --security-opt apparmor=unconfined --security-opt seccomp=unconfined \
  --cgroupns private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp:exec "$image")
for _ in $(seq 60); do
  state=$(docker exec "$box" systemctl is-system-running 2> /dev/null || true)
  case $state in running | degraded) break ;; esac
  sleep 1
done
case $state in running | degraded) ;; *) echo "systemd did not start: $state" && docker logs "$box" && exit 1 ;; esac

token=sta_canary-token-0123456789abcdefghijklmnopqrstuv
key=canary-model-key-0123456789
set_up_key=canary-set-up-key-0123456789

# play <settings> [ansible-playbook's arguments]: one run, its output in $work/out. No secret may ever be in it.
play() {
  local settings=$1
  shift
  echo "== ${as[*]}: $(basename "$settings") $*"
  local rc=0
  ansible-playbook -vvv --diff -i "$box," -c community.docker.docker "${as[@]}" -e ansible_python_interpreter=/usr/bin/python3 \
    -e "@$settings" "$@" station.yml > "$work/out" 2>&1 || rc=$?
  if grep -qF -e "$token" -e "$key" -e "$set_up_key" "$work/out"; then
    echo "a secret is in Ansible's output" && exit 1
  fi
  return "$rc"
}
fail() {
  echo "FAILED: $1"
  grep -A 20 -E '^(fatal|\[ERROR\])|^PLAY RECAP|"changed": true' "$work/out" | cut -c 1-1000 | tail -n 80 || tail -n 20 "$work/out"
  docker exec "$box" journalctl --no-pager -n 30 --grep station: || true
  exit 1
}
recap() { grep -E "ok=[0-9]+ +changed=" "$work/out" | tail -1; }
unchanged() { recap | grep -qE 'changed=0 .*failed=0'; }
in_box() { docker exec "$box" "$@"; }
# started <service>: when it last started.
started() { in_box "${systemctl[@]}" show -p ActiveEnterTimestampMonotonic --value "$1"; }

service=spanwire-station-builder
sessions=spanwire-station-sessions-builder
uid=$(in_box id -u "$user")
managed=/etc/spanwire-station-managed/$uid/builder.json
if [ "$user" = root ]; then
  config=/etc/spanwire-station/builder.json folder=/srv/work
  systemctl=(systemctl)
else
  config=/home/$user/.config/spanwire-station/builder.json folder=/home/$user/work
  systemctl=(runuser -u "$user" -- env "XDG_RUNTIME_DIR=/run/user/$uid" systemctl --user)
fi

printf '%s\n' '{"station_url": "https://spanwire.invalid", "station_name": "builder"}' > "$work/none.json"
cat > "$work/set.json" << JSON
{"station_url": "https://spanwire.invalid", "station_name": "builder", "station_token": "$token", "station_folders": ["$folder"],
 "station_opencode": {"command": "/usr/local/bin/opencode", "baseUrl": "http://127.0.0.1:8090/v1", "model": "m", "apiKey": "$key",
  "images": true, "webSearch": "exa"},
 "station_tasks": {"at_once": 1, "hours": "19:00-07:00"}, "station_updates": false, "station_working_copies": "keep"}
JSON
sed 's/"at_once": 1/"at_once": 2/' "$work/set.json" > "$work/changed.json"
sed 's/19:00-07:00/25:00-07:00/' "$work/set.json" > "$work/refused.json"
sed 's/spanwire.invalid/other.invalid/' "$work/set.json" > "$work/moved.json"

play "$work/set.json" --check || fail "a check of a fresh machine"
in_box test ! -e /etc/apt/sources.list.d/spanwire.list -a ! -e "$managed" || fail "a check changed the machine"
play "$work/none.json" && fail "a new station without a token and a folder was not refused"
grep -q "is registered here yet" "$work/out" || fail "it was refused for another reason"
in_box test ! -e "$managed" || fail "something was approved without being asked for"
if [ -n "${STATION:-}" ]; then # the package is there now
  docker cp -q "$STATION" "$box:/usr/bin/station"
  in_box chmod 755 /usr/bin/station
  printf '%s\n' "{\"station_url\": \"https://spanwire.invalid\", \"station_name\": \"builder\", \"station_token\": \"$token\",
\"station_set_up_key\": \"$set_up_key\", \"station_folders\": [\"$folder\"]}" > "$work/both.json"
  play "$work/both.json" && fail "a new station with a token and a set-up key was not refused"
  grep -q "not both" "$work/out" || fail "it was refused for another reason"
  in_box test ! -e "$managed" -a ! -e "$config" || fail "a refused pair wrote something"
fi

play "$work/set.json" || fail "the first run"
in_box test "$(in_box stat -c '%U %a' "$managed")" = "root 640" || fail "the administrator's file is not root's alone"
in_box test "$(in_box stat -c '%u %a' "$config")" = "$uid 600" || fail "the station's configuration is not its user's alone"
in_box "${systemctl[@]}" is-active --quiet "$service" "$sessions" || fail "the station does not run"
in_box "${systemctl[@]}" is-enabled --quiet "$service" || fail "the station does not start with the machine"

play "$work/set.json" || fail "the second run"
unchanged || fail "the second run changed something"
play "$work/set.json" --check || fail "a check of a machine that is set up"
unchanged || fail "a check finds something to change"

before=$(started "$service") held=$(started "$sessions")
play "$work/changed.json" || fail "a changed limit"
after=$(started "$service")
[ "$before" != "$after" ] || fail "a changed file did not restart the station"
[ "$held" = "$(started "$sessions")" ] || fail "the service that holds the sessions was restarted"
play "$work/changed.json" || fail "a run after the change"
unchanged || fail "a run after the change changed something"
[ "$after" = "$(started "$service")" ] || fail "the station was restarted without a change"

play "$work/none.json" || fail "a registered station without its token in the settings"
unchanged || fail "it changed something"
play "$work/moved.json" && fail "another address was not refused"
play "$work/refused.json" && fail "a file the station refuses was not reported"
grep -q "tasks.hours" "$work/out" || fail "the station's reason is not shown"
play "$work/set.json" || fail "a run that repairs the file"
in_box "${systemctl[@]}" is-active --quiet "$service" || fail "the station does not run after the repair"
echo "$base, station $(in_box station version), ${as[*]}: passed"
