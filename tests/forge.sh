#!/usr/bin/env bash
# Start a throwaway Forgejo of the real forge's release, with made-up accounts, for the
# queue's tests (internal/queue/forge_test.go):
#   tests/forge.sh DIR        (prints the JSON file's path; the forge runs on: kill $(cat DIR/pid))
# DIR is empty or missing and is the forge's whole state. The release is fetched once into
# DIR/../forgejo-bin, its checksum checked. Accounts: bruce (an administrator, as on the real
# forge), ann (stands for the person), aae-dev, aae-review, aae-merge, and the queue's two,
# merge-queue and merge-queue-trials, restricted as on the real forge; a token of each, every
# scope. Actions are off: the tests stand in for the repository's check.
set -euo pipefail
v=15.0.14
case $(uname -m) in
  aarch64) arch=arm64 sum=decd7162787847251e44c2932475f4ea8307adc0e91208946a43bdb8b0c3f6c8 ;;
  *) arch=amd64 sum=94196168d6cbe0046450f480160a2025d8f310a0da9f67c275e6db2ee8855031 ;;
esac
dir=$(realpath -m "${1:?usage: tests/forge.sh DIR}")
bin=${FORGEJO_BIN:-$(dirname "$dir")/forgejo-bin/forgejo}
if [ ! -x "$bin" ]; then
  mkdir -p "$(dirname "$bin")"
  curl -fsSL --retry 5 -o "$bin.part" "https://codeberg.org/forgejo/forgejo/releases/download/v$v/forgejo-$v-linux-$arch"
  echo "$sum  $bin.part" | sha256sum -c - >&2
  chmod +x "$bin.part" && mv "$bin.part" "$bin"
fi
mkdir -p "$dir"/{data,repos,log}
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])' 2>/dev/null || echo $((20000 + RANDOM % 20000)))
ini=$dir/app.ini
write_ini() {
  cat >"$ini" <<INI
APP_NAME = merge-queue test forge
RUN_MODE = prod
WORK_PATH = $dir
[database]
DB_TYPE = sqlite3
PATH = $dir/data/forgejo.db
[repository]
ROOT = $dir/repos
[server]
DOMAIN = 127.0.0.1
HTTP_ADDR = 127.0.0.1
HTTP_PORT = $port
ROOT_URL = http://127.0.0.1:$port/
DISABLE_SSH = true
OFFLINE_MODE = true
[service]
DISABLE_REGISTRATION = true
[log]
ROOT_PATH = $dir/log
MODE = file
[mailer]
ENABLED = false
[actions]
ENABLED = false
INI
}
fj() { "$bin" --work-path "$dir" --config "$ini" "$@"; }
write_ini
secret=$(fj generate secret SECRET_KEY) internal=$(fj generate secret INTERNAL_TOKEN)
write_ini
printf '[security]\nINSTALL_LOCK = true\nSECRET_KEY = %s\nINTERNAL_TOKEN = %s\n' "$secret" "$internal" >>"$ini"
fj migrate >"$dir/log/migrate.txt" 2>&1
tokens=""
for u in bruce ann aae-dev aae-review aae-merge merge-queue merge-queue-trials; do
  kind=()
  case $u in bruce) kind=(--admin) ;; merge-queue*) kind=(--restricted) ;; esac
  fj admin user create --username "$u" --email "$u@local.invalid" --password "$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
    --must-change-password=false "${kind[@]}" >>"$dir/log/users.txt" 2>&1
  t=$(fj admin user generate-access-token --username "$u" --token-name test --scopes all --raw)
  tokens+="${tokens:+,}\"$u\":\"$t\""
done
fj web >"$dir/log/web.txt" 2>&1 &
echo $! >"$dir/pid"
for _ in $(seq 300); do
  curl -fs "http://127.0.0.1:$port/api/v1/version" >/dev/null && break
  sleep 0.3
done
curl -fs "http://127.0.0.1:$port/api/v1/version" >/dev/null || { echo "the forge didn't answer" >&2; tail -20 "$dir/log/web.txt" >&2; exit 1; }
printf '{"url":"http://127.0.0.1:%s","tokens":{%s}}\n' "$port" "$tokens" >"$dir/forge.json"
echo "$dir/forge.json"
