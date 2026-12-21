#!/bin/bash
# Test for release-clean.sh against a fake Docker and a fake work root.
# Usage: test-release-clean.sh   (expects release-clean.sh and fake/docker next to it)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
testdata="$here/testdata-release-clean"
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
export FAKE_STATE="$T/state"; mkdir -p "$FAKE_STATE" "$T/work" "$T/tmp" "$T/units"
WORK="$T/work"; now=$(date +%s); d() { echo $(( now - $1 * 86400 )); }
dt() { date -u -d "@$(d $1)" '+%F %T +0000 UTC'; }

# containers: name|id|running|image|created
cat > "$FAKE_STATE/containers" <<E
prod-app|c01|1|i10|$(d 1)
prod-worker|c02|0|i11|$(d 40)
octo-old-test|c03|0|i40|$(d 30)
octo-new-rollback|c04|0|i41|$(d 2)
octo-old-qa|c05|0|i42|$(d 20)
octo-runner|c06|1|i43|$(d 40)
buildx_buildkit_keep-builder0|c07|0|i60|$(d 50)
buildx_buildkit_stale-builder0|c08|0|i61|$(d 50)
E
printf '%s\n' c01 c02 > "$FAKE_STATE/compose"
printf '%s\n' "c01|$WORK/prod-data/data|/data" "c06|$WORK/octo-runner-state/x|/x" > "$FAKE_STATE/binds"
printf '%s\n' "c01|v-used" "c03|anon-1" "c07|buildx_buildkit_keep-builder0_state" "c08|buildx_buildkit_stale-builder0_state" > "$FAKE_STATE/volume_links"
printf '%s\n' v-used anon-1 octo-gomod octo-cand-pgdata buildx_buildkit_keep-builder0_state buildx_buildkit_stale-builder0_state > "$FAKE_STATE/volumes"
# images: id|repo:tag|created
cat > "$FAKE_STATE/images" <<E
i10|local/x-app:rel-new|$(dt 1)
i11|local/x-app:rel-prev|$(dt 3)
i41|local/x-app:rel-old|$(dt 4)
i43|local/x-app:runner|$(dt 40)
i50|local/x-app:ancient|$(dt 60)
i51|local/x-ui:ancient|$(dt 60)
i52|local/x-app:recent|$(dt 5)
E
printf '%s\n' default keep-builder stale-builder > "$FAKE_STATE/builders"
# work directories with controlled modification times
for name in prod-data octo-unit-thing octo-go-cache octo-release-a octo-release-b octo-release-c octo-old-dev octo-recent-dev octo-ops-cleanup octo-runner-state; do
  mkdir -p "$WORK/$name"; echo x > "$WORK/$name/f"
done
touch -d "@$(d 1)"  "$WORK/octo-release-a/f" "$WORK/octo-recent-dev/f"
touch -d "@$(d 3)"  "$WORK/octo-release-b/f"
touch -d "@$(d 20)" "$WORK/octo-release-c/f"
touch -d "@$(d 30)" "$WORK/octo-old-dev/f" "$WORK/octo-unit-thing/f" "$WORK/octo-go-cache/f" "$WORK/octo-ops-cleanup/f" "$WORK/prod-data/f"
# The directory's own timestamp counts too: adding or removing an entry moves it.
for n in octo-old-dev octo-unit-thing octo-go-cache octo-ops-cleanup prod-data octo-release-c octo-runner-state; do touch -d "@$(d 30)" "$WORK/$n"; done
mkdir -p "$WORK/octo-runner-state/x"; touch -d "@$(d 30)" "$WORK/octo-runner-state/x"
echo "ExecStart=/bin/sh -c 'cd $WORK/octo-unit-thing/run; exec sleep 1'" > "$FAKE_STATE/../units/octo-unit-thing.service"
mkdir -p "$T/tmp/octo-old" "$T/tmp/octo-new" "$T/tmp/other"; touch -d "@$(d 20)" "$T/tmp/octo-old"

# database dumps: five matching files with distinct ages, plus a decoy that
# must never be treated as a dump (different name shape) and one in a
# subdirectory (maxdepth 1 means it is out of scope).
mkdir -p "$T/backups/nested"
for i in 1 2 3 4 5; do
  printf 'x' > "$T/backups/pg-before-dump$i.sql.gz"
  touch -d "@$(d $i)" "$T/backups/pg-before-dump$i.sql.gz"
done
printf 'x' > "$T/backups/notes.sql.gz";       touch -d "@$(d 30)" "$T/backups/notes.sql.gz"
printf 'x' > "$T/backups/nested/pg-before-nested.sql.gz"; touch -d "@$(d 30)" "$T/backups/nested/pg-before-nested.sql.gz"

cat > "$T/clean.conf" <<E
COMPOSE_PROJECT=prod
WORK_ROOT=$WORK
KEEP_NAME_PATTERN='^(octo-isolated-|octo-083-production|octo-go-cache|octo-ops-cleanup)'
BUILDERS_KEEP='default keep-builder'
BUILD_CACHE_KEEP_GB='default=5 keep-builder=9'
IMAGE_REPOS='local/x-app'
VOLUME_KEEP='^(octo-gomod|octo-go-)'
TMP_DIRS='$T/tmp'
UNIT_DIR='$T/units'
DOCKER='$testdata/fake/docker'
BACKUP_DIRS='$T/backups'
BACKUP_KEEP_NEWEST=3
E

out=$("$here/release-clean.sh" --config "$T/clean.conf")
fail() { echo "FAIL: $1"; echo "$out"; exit 1; }
has() { printf '%s\n' "$out" | grep -qF -- "$1"; }
hasnt() { ! printf '%s\n' "$out" | grep -qF -- "$1"; }

echo "$out"
# dry run: nothing is changed
[ ! -f "$FAKE_STATE/log" ] || { echo "FAIL: dry run changed state"; cat "$FAKE_STATE/log"; exit 1; }
has "builder    stale-builder" || fail "stale builder not listed"
hasnt "builder    keep-builder" || fail "kept builder listed"
has "container  octo-old-test" || fail "old test container not listed"
has "container  octo-old-qa" || fail "old qa container not listed"
hasnt "octo-new-rollback" || fail "recent rollback container listed"
hasnt "prod-worker" || fail "stopped compose container listed"
hasnt "octo-runner" || fail "running container listed"
! printf '%s
' "$out" | grep -q "container  buildx_buildkit_keep-builder0 " || fail "worker of a kept builder listed"
has "image      local/x-app:ancient" || fail "old unused image not listed"
hasnt "local/x-app:runner" || fail "image used by a running container listed"
hasnt "local/x-app:recent" || fail "recent image listed"
hasnt "local/x-app:rel-old" || fail "image within the newest three listed"
hasnt "local/x-ui" || fail "image of an unlisted repository listed"
has "volume     anon-1" || fail "anonymous volume listed under no container"
has "volume     octo-cand-pgdata" || fail "test volume not listed"
hasnt "volume     v-used" || fail "volume of a running container listed"
hasnt "volume     octo-gomod" || fail "kept volume listed"
hasnt "buildx_buildkit_keep-builder0_state" || fail "builder state volume listed"
has "work dir   $WORK/octo-old-dev" || fail "old work dir not listed"
has "work dir   $WORK/octo-release-c" || fail "third-newest release dir not listed"
hasnt "octo-release-a" || fail "newest release dir listed"
hasnt "octo-release-b" || fail "second newest release dir listed"
hasnt "octo-recent-dev" || fail "recent work dir listed"
hasnt "octo-unit-thing" || fail "unit-referenced dir listed"
hasnt "octo-runner-state" || fail "dir holding a live mount listed"
hasnt "octo-go-cache" || fail "keep-pattern dir listed"
hasnt "octo-ops-cleanup" || fail "the cleanup's own dir listed"
hasnt "prod-data" || fail "live data dir listed"
has "temp       $T/tmp/octo-old" || fail "old temp entry not listed"
hasnt "octo-new" || fail "recent temp entry listed"
hasnt "tmp/other" || fail "unrelated temp entry listed"
has "db dump    $T/backups/pg-before-dump4.sql.gz" || fail "4th-newest dump not listed"
has "db dump    $T/backups/pg-before-dump5.sql.gz" || fail "oldest dump not listed"
hasnt "pg-before-dump1" || fail "newest dump listed"
hasnt "pg-before-dump2" || fail "second-newest dump listed"
hasnt "pg-before-dump3" || fail "third-newest dump listed"
hasnt "notes.sql.gz" || fail "non-dump file listed"
hasnt "pg-before-nested" || fail "dump in a subdirectory listed"
has "mode=dry-run" || fail "mode line"

# apply: exactly the listed objects go
out=$("$here/release-clean.sh" --config "$T/clean.conf" --apply)
sorted_log=$(sort "$FAKE_STATE/log")
expected=$(printf '%s\n' "buildx rm stale-builder" "buildx prune -f --builder keep-builder --keep-storage 9GB" "builder prune -f --keep-storage 5GB" "rm c03" "rm c05" "rmi local/x-app:ancient" "volume rm anon-1" "volume rm octo-cand-pgdata" "volume rm buildx_buildkit_stale-builder0_state" | sort)
[ "$sorted_log" = "$expected" ] || { echo "FAIL: unexpected calls"; diff <(echo "$expected") <(echo "$sorted_log"); exit 1; }
[ -d "$WORK/octo-old-dev" ] && fail "old work dir still there"
[ -d "$WORK/octo-release-c" ] && fail "old release dir still there"
[ -d "$WORK/octo-unit-thing" ] && [ -d "$WORK/octo-recent-dev" ] && [ -d "$WORK/prod-data" ] || fail "a kept dir was removed"
[ -d "$T/tmp/octo-old" ] && fail "old temp entry still there"
[ -d "$T/tmp/octo-new" ] && [ -d "$T/tmp/other" ] || fail "a kept temp entry was removed"
[ -f "$T/backups/pg-before-dump4.sql.gz" ] && fail "old dump still there"
[ -f "$T/backups/pg-before-dump5.sql.gz" ] && fail "oldest dump still there"
[ -f "$T/backups/pg-before-dump1.sql.gz" ] && [ -f "$T/backups/pg-before-dump2.sql.gz" ] && [ -f "$T/backups/pg-before-dump3.sql.gz" ] || fail "a kept dump was removed"
[ -f "$T/backups/notes.sql.gz" ] || fail "the decoy file was removed"
[ -f "$T/backups/nested/pg-before-nested.sql.gz" ] || fail "a nested dump was removed"
grep -q '^i43|' "$FAKE_STATE/images" || fail "running container's image was removed"
has "mode=apply" || fail "mode line"
echo "second run lists nothing to remove:"
out=$("$here/release-clean.sh" --config "$T/clean.conf" --apply)
has "removed builders=0 containers=0 image_tags=0 volumes=0 work_dirs=0 temp_entries=0 db_dumps=0" || fail "second run removed more"
# No filtered containers, builders, mounts, units, release directories, or
# tags for the second repository. Exercise the nounset/pipefail paths.
: > "$FAKE_STATE/builders"
: > "$FAKE_STATE/binds"
mkdir "$T/empty-units" "$T/empty-work" "$T/empty-work/octo-old"
touch -d "@$(d 20)" "$T/empty-work/octo-old"
cat >> "$T/clean.conf" <<E
WORK_ROOT='$T/empty-work'
UNIT_DIR='$T/empty-units'
IMAGE_REPOS='local/clock local/empty local/precise'
IMAGE_KEEP_NEWEST=1
E
# Sorting the wall-clock text would keep the older image and remove the newer one.
cat > "$FAKE_STATE/images" <<E
i70|local/clock:older|2001-01-02 02:00:00 +0800 CST
i71|local/clock:newer|2001-01-01 23:00:00 +0000 UTC
i72|local/clock:unknown|not-a-date
i73|local/precise:a-older|2001-01-02T01:00:00.100000000Z
i74|local/precise:z-newer|2001-01-02T01:00:00.900000000Z
E
out=$("$here/release-clean.sh" --config "$T/clean.conf")
has "image      local/clock:older" || fail "older cross-zone image not listed"
hasnt "local/clock:newer" || fail "newer cross-zone image listed"
hasnt "local/clock:unknown" || fail "unknown creation date displaced a known image"
has "work dir   $T/empty-work/octo-old" || fail "empty protection lists broke work enumeration"
has "image      local/precise:a-older" || fail "subsecond order ignored"
hasnt "local/precise:z-newer" || fail "newer image with same second listed"
has "removed builders=0 containers=0 image_tags=2" || fail "empty inventory was not accepted"
# An inventory or pattern failure must not be treated like a valid empty list.
printf "UNIT_DIR='%s/not-present'\n" "$T" >> "$T/clean.conf"
if "$here/release-clean.sh" --config "$T/clean.conf" >/dev/null 2>&1; then
  fail "could not read unit inventory but cleanup continued"
fi
echo "all checks passed"
