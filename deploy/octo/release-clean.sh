#!/bin/bash
# Keep the deployment host's disk under control after a release or rollback.
#
#   release-clean.sh --config <file> [--apply]
#
# Without --apply it only lists what would go. With --apply it removes, inside
# these categories and nothing else:
#   1. build builders that are not on the keep list, then build cache above
#      the configured ceiling of each kept builder;
#   2. stopped containers outside the production project, older than the
#      container retention;
#   3. images of the listed repositories that no remaining container uses,
#      beyond the newest few per repository and older than the image retention;
#   4. volumes no remaining container uses and that are not on the keep list;
#   5. work directories under WORK_ROOT that nothing live refers to and that
#      stopped changing before the work retention;
#   6. leftover temp entries on the Linux side and the Windows side;
#   7. database dumps beyond the newest few (never the newest one).
# Anything a running container, the production project or a systemd unit
# refers to is never touched. Output is names, counts and sizes only.
set -euo pipefail

usage() { sed -n '3,5p' "$0" | sed 's/^# \{0,1\}//'; exit "${1:-0}"; }

CONFIG= APPLY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --config) CONFIG="$2"; shift 2 ;;
    --apply) APPLY=1; shift ;;
    -h|--help) usage 0 ;;
    *) echo "unknown argument: $1" >&2; usage 2 ;;
  esac
done
[ -n "$CONFIG" ] || usage 2
# shellcheck source=/dev/null
. "$CONFIG"
: "${COMPOSE_PROJECT:?COMPOSE_PROJECT is required}" "${WORK_ROOT:?WORK_ROOT is required}"
KEEP_PATHS="${KEEP_PATHS:-}"
KEEP_NAME_PATTERN="${KEEP_NAME_PATTERN:-^$}"
KEEP_RELEASE_PREFIX="${KEEP_RELEASE_PREFIX:-octo-release-}"
KEEP_RELEASE_DIRS="${KEEP_RELEASE_DIRS:-2}"
WORK_MAX_AGE_DAYS="${WORK_MAX_AGE_DAYS:-14}"
IMAGE_REPOS="${IMAGE_REPOS:-}"
IMAGE_KEEP_NEWEST="${IMAGE_KEEP_NEWEST:-3}"
IMAGE_MAX_AGE_DAYS="${IMAGE_MAX_AGE_DAYS:-14}"
VOLUME_KEEP="${VOLUME_KEEP:-^$}"
CONTAINER_MAX_AGE_DAYS="${CONTAINER_MAX_AGE_DAYS:-14}"
BUILDERS_KEEP="${BUILDERS_KEEP:-default}"
BUILD_CACHE_KEEP_GB="${BUILD_CACHE_KEEP_GB:-default=12}"
TMP_DIRS="${TMP_DIRS:-/tmp /var/tmp}"
HOST_TEMP_DIRS="${HOST_TEMP_DIRS:-}"
TEMP_MAX_AGE_DAYS="${TEMP_MAX_AGE_DAYS:-7}"
# Database dumps. Empty BACKUP_DIRS disables the category entirely.
BACKUP_DIRS="${BACKUP_DIRS:-}"
BACKUP_KEEP_NEWEST="${BACKUP_KEEP_NEWEST:-3}"
BACKUP_NAME_PATTERN="${BACKUP_NAME_PATTERN:-^pg-before-.*[.]sql[.]gz$}"
WORK_PREFIX="${WORK_PREFIX:-octo-}"
UNIT_DIR="${UNIT_DIR:-/etc/systemd/system}"
DOCKER="${DOCKER:-docker}"
MODE=dry-run; [ "$APPLY" = 1 ] && MODE=apply

say() { printf '%s\n' "$*"; }
run() { if [ "$APPLY" = 1 ]; then "$@" >/dev/null; else say "   would run: $*"; fi; }
epoch_of() { # an ISO time or epoch seconds -> epoch seconds, 0 when unknown
  local t
  case "$1" in
    '') echo 0 ;;
    *[!0-9]*)
      # Docker prints "2026-12-06 17:55:07 +0800 CST"; the trailing zone
      # abbreviation confuses date -d, the numeric offset is enough.
      t=$(printf '%s' "$1" | sed -E 's/ [A-Z]{2,5} ?$//')
      date -d "$t" +%s.%N 2>/dev/null || echo 0 ;;
    *) echo "$1" ;;
  esac
}
age_days() { echo $(( ( $(date +%s) - "$1" ) / 86400 )); }
keep_by_name() {
  local rc=0
  grep -Eq -- "$2" <<< "$1" || rc=$?
  if [ "$rc" -gt 1 ]; then say "cannot evaluate protection pattern; stopping here" >&2; exit 1; fi
  return "$rc"
}
alt() { printf '%s\n' "$@" | paste -sd'|' -; }
free_gb() { df -BG --output=avail "$1" 2>/dev/null | tail -1 | tr -dc '0-9'; }
used_gb() { df -BG --output=used "$1" 2>/dev/null | tail -1 | tr -dc '0-9'; }
newest_timestamp() { LC_ALL=C find "$1" -xdev -printf '%T@\n' 2>/dev/null | LC_ALL=C sort -n | tail -1; }

n_builders=0 n_containers=0 n_images=0 n_volumes=0 n_work=0 n_temp=0
n_backups=0
before_used=$(used_gb /) before_free=$(free_gb /)
say "cleanup mode=$MODE distro_used_gb=$before_used host_free_gb=$before_free"

# --- what is live and must stay ---------------------------------------------
compose_ids=$("$DOCKER" ps -aq --filter "label=com.docker.compose.project=$COMPOSE_PROJECT")
[ -n "$compose_ids" ] || { say "no container belongs to project $COMPOSE_PROJECT; stopping here" >&2; exit 1; }
running_ids=$("$DOCKER" ps -q)
[ -n "$running_ids" ] || { say "no container is running; stopping here" >&2; exit 1; }
stay_ids=$(printf '%s\n' $compose_ids $running_ids | sort -u)
# A missing Docker inventory must stop cleanup. No unit matches (grep 1)
# are normal; unreadable unit files or an invalid pattern are not.
protected_paths=$("$DOCKER" inspect --format '{{range .Mounts}}{{if eq .Type "bind"}}{{.Source}}{{"\n"}}{{end}}{{end}}' $stay_ids)
unit_paths=$(grep -rhoE "${WORK_ROOT}/[A-Za-z0-9._/-]+" "$UNIT_DIR" || [ "$?" -eq 1 ])
is_protected_path() {
  local p q; p=$(realpath -m -- "$1")
  case "$p" in "$WORK_ROOT"/*) ;; *) return 0 ;; esac
  while IFS= read -r q; do
    [ -n "$q" ] || continue
    q=$(realpath -m -- "$q") || return 0
    case "$p" in "$q"|"$q"/*) return 0 ;; esac
    case "$q" in "$p"/*) return 0 ;; esac
  done < <(printf '%s\n' $KEEP_PATHS "$protected_paths" "$unit_paths")
  return 1
}

# --- 1. builders and build cache --------------------------------------------
builders_alt=$(alt $BUILDERS_KEEP)
builders=$("$DOCKER" buildx ls | awk 'NR > 1 && NF && $1 != "\\_" {gsub(/\*/, "", $1); print $1}')
for b in $builders; do
  if ! keep_by_name "$b" "^($builders_alt)$"; then
    say "builder    $b"
    run "$DOCKER" buildx rm "$b"; n_builders=$((n_builders + 1))
  fi
done
for b in $BUILDERS_KEEP; do
  keep_gb=$(printf '%s\n' $BUILD_CACHE_KEEP_GB | awk -F= -v b="$b" '$1 == b {print $2}')
  keep_gb=${keep_gb:-12}
  say "build cache $b: keep at most ${keep_gb}GB"
  if [ "$b" = default ]; then
    run "$DOCKER" builder prune -f --keep-storage "${keep_gb}GB"
  else
    run "$DOCKER" buildx prune -f --builder "$b" --keep-storage "${keep_gb}GB"
  fi
done

# --- 2. stopped containers outside the project ------------------------------
compose_names=$("$DOCKER" inspect --format '{{.Name}}' $compose_ids | sed 's#^/##' | sort)
compose_alt=$(alt $compose_names)
gone_ids=()
while IFS='|' read -r name id running created; do
  name=${name#/}
  [ "$running" = 0 ] || continue
  keep_by_name "$name" "^($compose_alt)$" && continue
  keep_by_name "$name" "^buildx_buildkit_($builders_alt)[0-9]+$" && continue
  e=$(epoch_of "$created"); e=${e%%.*}
  [ "$e" -gt 0 ] || continue
  [ "$(age_days "$e")" -ge "$CONTAINER_MAX_AGE_DAYS" ] || continue
  say "container  $name (created $(date -d "@$e" +%F))"
  id=${id:0:12}
  run "$DOCKER" rm -f "$id"; gone_ids+=("$id"); n_containers=$((n_containers + 1))
done < <("$DOCKER" inspect --format '{{.Name}}|{{.Id}}|{{if .State.Running}}1{{else}}0{{end}}|{{.Created}}' $("$DOCKER" ps -aq))
# A dry run removes nothing; later steps still judge against the state the
# apply run will have, so the list is the same in both modes.
# Before Bash 4.4 nounset rejects even an explicitly initialized empty array.
# Keep an empty first input record for awk when no containers were removed.
left_ids=$("$DOCKER" ps -aq |
  awk 'NR==FNR {if (NF) gone[$1]=1; next} NF && !($1 in gone)' \
    <(printf '%s\n' ${gone_ids[@]+"${gone_ids[@]}"}) - | sort -u)
[ -n "$left_ids" ] || { say "unable to establish remaining containers; stopping here" >&2; exit 1; }

# --- 3. images of the listed repositories -----------------------------------
used_images=$("$DOCKER" inspect --format '{{.Image}}' $left_ids | sed 's/^sha256://' | cut -c1-12 | sort -u)
used_alt=$(alt $used_images)
for repo in $IMAGE_REPOS; do
  # Docker timestamps may have different UTC offsets. Unknown dates are
  # kept and must not displace a known recent image in the retention set.
  tags=$("$DOCKER" images --format '{{.ID}}|{{.Repository}}:{{.Tag}}|{{.CreatedAt}}' "$repo" |
    while IFS='|' read -r id ref created; do
      e=$(epoch_of "$created"); [ "${e%%.*}" -gt 0 ] || continue
      printf '%s|%s|%s\n' "$e" "$id" "$ref"
    done | LC_ALL=C sort -t'|' -k1,1nr -k3,3)
  rank=0
  while IFS='|' read -r e id ref; do
    [ -n "$id" ] || continue
    e=${e%%.*}
    rank=$((rank + 1))
    [ "$rank" -gt "$IMAGE_KEEP_NEWEST" ] || continue
    keep_by_name "$id" "^($used_alt)$" && continue
    [ "$(age_days "$e")" -ge "$IMAGE_MAX_AGE_DAYS" ] || continue
    say "image      $ref (created $(date -d "@$e" +%F))"
    if [ "$APPLY" = 1 ]; then
      "$DOCKER" rmi "$ref" >/dev/null 2>&1 || { say "   kept (still referenced)"; continue; }
      n_images=$((n_images + 1))
    else
      say "   would run: $DOCKER rmi $ref"; n_images=$((n_images + 1))
    fi
  done <<< "$tags"
done

# --- 4. volumes no remaining container uses ---------------------------------
used_volumes=$("$DOCKER" inspect --format '{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}}{{"\n"}}{{end}}{{end}}' $left_ids | sort -u)
used_volumes_alt=$(alt $used_volumes)
while IFS= read -r v; do
  [ -n "$v" ] || continue
  keep_by_name "$v" "^($used_volumes_alt)$" && continue
  keep_by_name "$v" "$VOLUME_KEEP" && continue
  say "volume     $v"
  run "$DOCKER" volume rm "$v"; n_volumes=$((n_volumes + 1))
done < <("$DOCKER" volume ls -q)

# --- 5. work directories ----------------------------------------------------
kept_releases=$(for d in "$WORK_ROOT"/"$KEEP_RELEASE_PREFIX"*; do
  [ -d "$d" ] || continue
  newest=$(newest_timestamp "$d") || exit 1
  printf '%s|%s\n' "$newest" "$d"
done | LC_ALL=C sort -t'|' -k1,1nr -k2,2 | awk -v n="$KEEP_RELEASE_DIRS" 'NR <= n' | cut -d'|' -f2-)
for d in "$WORK_ROOT"/"$WORK_PREFIX"*; do
  [ -e "$d" ] || continue
  [ -L "$d" ] || [ -d "$d" ] || continue
  case $'\n'"$kept_releases"$'\n' in *$'\n'"$d"$'\n'*) continue ;; esac
  keep_by_name "${d##*/}" "$KEEP_NAME_PATTERN" && continue
  is_protected_path "$d" && continue
  newest=$(newest_timestamp "$d")
  newest=${newest%%.*}
  [ -n "$newest" ] && [ "$(age_days "$newest")" -ge "$WORK_MAX_AGE_DAYS" ] || continue
  mountpoint -q "$d" 2>/dev/null && continue
  say "work dir   $d (last change $(date -d "@$newest" +%F))"
  if [ "$APPLY" = 1 ]; then rm -rf --one-file-system -- "$d"; fi
  n_work=$((n_work + 1))
done

# --- 6. leftover temp entries -----------------------------------------------
for dir in $TMP_DIRS $HOST_TEMP_DIRS; do
  [ -d "$dir" ] || continue
  while IFS= read -r t; do
    say "temp       $t"
    if [ "$APPLY" = 1 ]; then rm -rf --one-file-system -- "$t"; fi
    n_temp=$((n_temp + 1))
  done < <(find "$dir" -mindepth 1 -maxdepth 1 -name "${WORK_PREFIX}*" -mtime +"$TEMP_MAX_AGE_DAYS" 2>/dev/null)
done

# --- 7. database dumps ------------------------------------------------------
# A dump is the fallback for the whole database, so the newest one always
# stays regardless of the configured count. A count below one is clamped to
# one for the same reason: a bad config must not be able to delete every copy.
if [ -n "$BACKUP_DIRS" ]; then
  keep_backups=$BACKUP_KEEP_NEWEST
  case "$keep_backups" in ''|*[!0-9]*) keep_backups=3 ;; esac
  [ "$keep_backups" -ge 1 ] || keep_backups=1
  backup_list=$(mktemp)
  for dir in $BACKUP_DIRS; do
    [ -d "$dir" ] || continue
    find "$dir" -xdev -maxdepth 1 -type f -name '*.sql.gz' -printf '%T@ %s %p
' 2>/dev/null |
      awk -v pat="$BACKUP_NAME_PATTERN" '{ name=$3; sub(/^.*\//, "", name); if (name ~ pat) print }'
  done | LC_ALL=C sort -k1,1nr -k3 > "$backup_list"
  if [ -s "$backup_list" ]; then
    total_backups=$(wc -l < "$backup_list")
    if [ "$total_backups" -gt "$keep_backups" ]; then
      while read -r _ size path; do
        say "db dump    $path ($(awk -v b="$size" 'BEGIN{printf "%.0f MB", b/1048576}'))"
        if [ "$APPLY" = 1 ]; then rm -f -- "$path"; fi
        n_backups=$((n_backups + 1))
      done < <(tail -n +$((keep_backups + 1)) "$backup_list")
    fi
  fi
  rm -f "$backup_list"
fi

after_used=$(used_gb /) after_free=$(free_gb /)
say "removed builders=$n_builders containers=$n_containers image_tags=$n_images volumes=$n_volumes work_dirs=$n_work temp_entries=$n_temp db_dumps=$n_backups"
say "after mode=$MODE distro_used_gb=$after_used host_free_gb=$after_free"
