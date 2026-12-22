#!/bin/sh
# Creates .env from .env.example with random passwords. An existing file is left alone: the databases use what is in it.
set -eu
cd "$(dirname "$0")/.."
if [ -e .env ]; then
    exit 0
fi
umask 077
while IFS= read -r line; do
    case "$line" in
        # The letter in front keeps NATS from reading a password as a number.
        [A-Z]*=) printf '%ss%s\n' "$line" "$(od -An -N20 -tx1 /dev/urandom | tr -d ' \n')" ;;
        *) printf '%s\n' "$line" ;;
    esac
done < .env.example > .env.tmp
mv .env.tmp .env
echo "created .env with random passwords"
