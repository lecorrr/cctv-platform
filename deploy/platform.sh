# shellcheck shell=sh
# For the scripts that work with Docker Compose and with Kubernetes alike. PLATFORM says which one it is, and the file
# for it has $settings, the file with the settings and passwords of this installation, and these functions:
#   run NAME ARGUMENTS...      one of the administrator's programs: ctl, setup, postgres-client, restic, opcli
#   inside NAME COMMAND...     a command in the container of a running program
#   programs                   the names of everything that is there
#   stop NAME...               stop them
#   start NAME...              start them and wait until they work
#   stop_services              stop everything but the databases
#   start_services             start everything and wait until it works
#   start_demo                 start the simulator and its cameras, with what is in $settings
#   cut_the_power              kill everything at once
#   log NAME HOURS             what it has logged lately
#   states                     which containers there are, how often they started again, and why
#   load                       what each of them takes of the processor and the memory
#   versions                   of the programs that run the containers
#   data_folder                where the volumes are on this server
platform=${PLATFORM:-compose}
services="mediamtx ingest indexer alerter recorder api centre uplink"

fail() {
    echo "$1" >&2
    exit 1
}

case "$platform" in
    compose | kubernetes) ;;
    *) fail "PLATFORM is compose or kubernetes, not $platform" ;;
esac
# shellcheck source=deploy/platform/compose.sh
. "deploy/platform/$platform.sh"
