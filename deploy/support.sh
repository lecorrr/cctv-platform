#!/bin/sh
# Packs what the vendor needs to find a fault at a site that has no internet: how the services and the databases are
# doing, their metrics and logs of the last hours, and the state of this server. There are no plates, no videos and no
# passwords in it.
set -eu
cd "$(dirname "$0")/.."
hours=${HOURS:-6}
name=support-$(date +%Y%m%d-%H%M%S)

compose() { docker compose --profile '*' --progress quiet "$@"; }

umask 077
folder=$(mktemp -d)
trap 'rm -rf "$folder"' EXIT
trap 'exit 130' INT TERM
mkdir "$folder/$name" "$folder/$name/logs" "$folder/$name/server"
cd "$folder/$name"
project=$OLDPWD

# try FILE COMMAND notes what does not work and goes on: something is broken where this is needed.
try() {
    file=$1
    shift
    if ! (cd "$project" && "$@" < /dev/null) > "$file" 2> "$folder/error"; then
        printf '%s: %s\n' "$file" "$(tail -n 1 "$folder/error")" >> problems.txt
        cat "$folder/error" >> "$file"
    fi
}

echo "reading the databases and the metrics of the last $hours hours"
if (cd "$project" && compose run --rm --no-TTY ctl support -hours "$hours" < /dev/null) > "$folder/platform.tar.gz"; then
    tar -xzf "$folder/platform.tar.gz"
else
    echo "platform: cctvctl could not read the databases" >> problems.txt
fi

echo "reading the logs"
for service in $(cd "$project" && compose ps --all --services); do
    try "logs/$service.txt" compose logs --no-color --no-log-prefix --timestamps --since "${hours}h" "$service"
done

containers=$(cd "$project" && compose ps --all --quiet)
try server/containers.txt compose ps --all
# shellcheck disable=SC2086 # one word for each container
try server/restarts.txt docker inspect --format \
    '{{.Name}} restarts={{.RestartCount}} oom={{.State.OOMKilled}} exit={{.State.ExitCode}} started={{.State.StartedAt}}' $containers
# shellcheck disable=SC2086
try server/load.txt docker stats --no-stream $containers
try server/docker.txt docker version
try server/disk.txt df -h / "$(docker info --format '{{.DockerRootDir}}')"
try server/memory.txt free -m
try server/system.txt sh -c 'uname -a; uptime; nproc; date'
if command -v timedatectl > /dev/null; then
    try server/clock.txt timedatectl
fi

# Whatever a program may have written into its log, no secret leaves this server.
sed -nE 's/^[A-Z_]*(PASSWORD|KEY|SECRET)=(.+)$/\2/p' "$project/.env" > "$folder/secrets"
for file in $(grep -rlF -f "$folder/secrets" . || true); do
    rm "$file"
    echo "$file: left out, because a password of .env is in it" >> problems.txt
done

tar -czf "$project/$name.tar.gz" -C "$folder" "$name"
[ ! -e problems.txt ] || { echo "missing in it:"; cat problems.txt; }
echo "saved $name.tar.gz, $(du -h "$project/$name.tar.gz" | cut -f 1)"
