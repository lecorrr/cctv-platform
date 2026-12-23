#!/bin/sh
# Prints one line for each table that a backup must bring back as it was: its name, its rows and a hash of them. Of the
# audit log only the first records count, as many as the argument says, because a restore adds one.
set -eu
for table in installation licences camera_groups devices cameras users user_camera_groups watch_entries alerts \
    alert_sightings alert_videos "audit_records WHERE seq <= ${1:?how many audit records}"; do
    echo "SELECT '${table%% *}', count(*), md5(string_agg(line, '|' ORDER BY line)) FROM (SELECT t::text AS line FROM ${table%% *} t ${table#"${table%% *}"}) AS lines;"
done | psql --quiet --no-psqlrc --tuples-only --no-align --field-separator=' ' --set ON_ERROR_STOP=1
