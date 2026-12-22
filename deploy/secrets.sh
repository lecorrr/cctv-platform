#!/bin/sh
# Creates .env from .env.example with random passwords. An existing file is left alone: the databases use what is in it.
set -eu
cd "$(dirname "$0")/.."
if [ -e .env ]; then
    exit 0
fi
if docker volume inspect cctv-platform_postgres > /dev/null 2>&1; then
    echo "The databases of an earlier installation are still here and expect the passwords in its .env." >&2
    echo "Copy that file to this folder, or delete the databases with: make destroy" >&2
    exit 1
fi
umask 077
while IFS= read -r line; do
    case "$line" in
        [A-Z]*=)
            random=$(od -An -N20 -tx1 /dev/urandom | tr -d ' \n')
            if [ "${#random}" -ne 40 ]; then
                echo "cannot make a random password" >&2
                exit 1
            fi
            # The letter in front keeps NATS from reading a password as a number.
            line="${line}s$random"
            ;;
    esac
    printf '%s\n' "$line"
done < .env.example > .env.tmp
mv .env.tmp .env
echo "created .env with random passwords"
