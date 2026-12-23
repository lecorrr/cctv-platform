#!/bin/sh
# Packs what the vendor needs to find a fault at a site that has no internet: how the services and the databases are
# doing, their metrics and logs of the last hours, and the state of this server. There are no plates, no videos and no
# passwords in it. HOURS says how far it goes back, and OUTPUT into which folder it comes.
set -eu
cd "$(dirname "$0")/.."
. deploy/platform.sh
hours=${HOURS:-6}
name=support-$(date +%Y%m%d-%H%M%S)
saved=${OUTPUT:+$OUTPUT/}$name.tar.gz

umask 077
folder=$(mktemp -d)
trap 'rm -rf "$folder"' EXIT
trap 'exit 130' INT TERM
package=$folder/$name
mkdir "$package" "$package/logs" "$package/server"

# try FILE COMMAND notes what does not work and goes on: something is broken where this is needed.
try() {
    file=$1
    shift
    if ! "$@" < /dev/null > "$package/$file" 2> "$folder/error"; then
        printf '%s: %s\n' "$file" "$(tail -n 1 "$folder/error")" >> "$package/problems.txt"
        cat "$folder/error" >> "$package/$file"
    fi
}
system() { uname -a && uptime && nproc && date; }

echo "reading the databases and the metrics of the last $hours hours"
if run ctl support -hours "$hours" < /dev/null > "$folder/platform.tar.gz"; then
    tar -xzf "$folder/platform.tar.gz" -C "$package"
else
    echo "platform: cctvctl could not read the databases" >> "$package/problems.txt"
fi

echo "reading the logs"
for program in $(programs); do
    try "logs/$program.txt" log "$program" "$hours"
done
try server/containers.txt states
try server/load.txt load
try server/versions.txt versions
try server/disk.txt df -h / "$(data_folder)"
try server/memory.txt free -m
try server/system.txt system
if command -v timedatectl > /dev/null; then
    try server/clock.txt timedatectl
fi

# Whatever a program may have written into its log, no secret leaves this server.
sed -nE 's/^[A-Z_]*(PASSWORD|KEY|SECRET)=(.+)$/\2/p' "$settings" > "$folder/secrets"
for file in $(cd "$package" && grep -rlF -f "$folder/secrets" . || true); do
    rm "$package/$file"
    echo "$file: left out, because a password of this installation is in it" >> "$package/problems.txt"
done

tar -czf "$saved" -C "$folder" "$name"
[ ! -e "$package/problems.txt" ] || { echo "missing in it:"; cat "$package/problems.txt"; }
echo "saved $saved, $(du -h "$saved" | cut -f 1)"
