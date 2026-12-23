#!/bin/sh
# Creates .env from .env.example with random passwords, and after an update adds the lines that are new. It never
# changes a line that is there: the databases use what is in it. The centre of the demo has a file of its own.
set -eu
cd "$(dirname "$0")/.."
env=${ENV_FILE:-.env}
project=${PROJECT:-cctv-platform}

random() {
    random=$(od -An -N20 -tx1 /dev/urandom | tr -d ' \n')
    if [ "${#random}" -ne 40 ]; then
        echo "cannot make a random password" >&2
        exit 1
    fi
    # The letter in front keeps NATS from reading a password as a number.
    printf 's%s' "$random"
}

umask 077
trap 'rm -f "$env.tmp"' EXIT
if [ ! -e "$env" ]; then
    if docker volume inspect "${project}_postgres" > /dev/null 2>&1; then
        echo "The databases of an earlier installation are still here and expect the passwords in its $env." >&2
        echo "Copy that file to this folder, or delete the databases with: make destroy" >&2
        exit 1
    fi
    while IFS= read -r line; do
        case "$line" in
            [A-Z]*=) line="$line$(random)" ;;
        esac
        printf '%s\n' "$line"
    done < .env.example > "$env.tmp"
    mv "$env.tmp" "$env"
    echo "created $env with random passwords"
    exit 0
fi

cp "$env" "$env.tmp"
added=
while IFS= read -r line; do
    name=${line%%=*}
    case "$line" in
        [A-Z]*=*) ;;
        *) continue ;;
    esac
    if grep -q "^$name=" "$env"; then
        continue
    fi
    case "$line" in
        *=) line="$line$(random)" ;;
    esac
    # An editor may have left the last line without its end.
    [ -z "$(tail -c 1 "$env.tmp")" ] || echo >> "$env.tmp"
    printf '%s\n' "$line" >> "$env.tmp"
    added="$added $name"
done < .env.example
if [ -n "$added" ]; then
    mv "$env.tmp" "$env"
    echo "added to $env:$added"
fi
