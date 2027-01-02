#!/usr/bin/env bash
# Checks that the windsor CLI in this checkout still works with older core releases. It composes the
# newest patch of each of the last two core minors for every platform, builds each Flux Kustomization
# with kustomize, and compares the manifests with those from the newest released CLI. See README.md.
#
# Needs bash, git, go, gh, jq and kustomize. No cluster, cloud login or secret.
#
# Optional environment:
#   CORE_VERSIONS  core tags to check, e.g. "v0.9.2 v0.8.0"
#   REF_VERSION    CLI tag that makes the reference manifests
#   PLATFORMS      platforms to check, e.g. "metal aws"
#   JOBS           parallel workers, default is the CPU count
#   KEEP_WORK      set to keep the work directory

set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
CORE_REPO="windsorcli/core"
CLI_REPO="windsorcli/cli"

# die prints the message as a CI error and exits.
die() {
  echo "::error::$*" >&2
  exit 1
}

# releases prints the published release tags of a repository, without drafts and pre-releases.
releases() {
  gh api --paginate "repos/$1/releases?per_page=100" \
    --jq '.[] | select((.draft or .prerelease) | not) | .tag_name' |
    grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | sort -t. -k1.2,1n -k2,2n -k3,3n
}

# minor_of prints the minor of a tag, e.g. v0.9 for v0.9.2.
minor_of() {
  echo "${1%.*}"
}

# values_file prints the values file for a core tag, preferring the override directory of its minor.
values_file() {
  local minor override
  minor=$(minor_of "$1")
  override="$HERE/values/$minor/$2"
  if [ -f "$override" ]; then echo "$override"; else echo "$HERE/values/$2"; fi
}

# first_line prints the useful part of an error log on one line. It drops colors and blank lines.
first_line() {
  sed -e $'s/\033\\[[0-9;]*m//g' "$1" | grep -v '^[[:space:]]*$' | head -n 12 | tr '\n' ' ' |
    sed -e "s|${WORK}[^ ]*/core/||g" | cut -c1-600
}

# record appends one failure to the results of this worker.
record() {
  printf '%s\t%s\t%s\t%s\n' "$CORE" "$PLATFORM" "$1" "$2" >>"$RESULT"
}

# compose writes the Flux Kustomizations that a CLI composes into a directory, one JSON file each,
# and blueprint.json. A warning counts as a failure, because 'show' exits 0 on a composition error.
compose() {
  local bin=$1 out=$2 name
  mkdir -p "$out"
  "$bin" show blueprint -c "$CONTEXT" --json >"$out/blueprint.json" 2>"$out/err" || return 1
  grep -q 'Warning:' "$out/err" && return 1
  "$bin" show kustomization -c "$CONTEXT" --json >"$out/names.json" 2>"$out/err" || return 1
  for name in $(jq -r '.[]' "$out/names.json"); do
    "$bin" show kustomization "$name" -c "$CONTEXT" --json >"$out/k-$name.json" 2>"$out/err" || return 1
  done
}

# build renders one Flux Kustomization the way Flux does: it appends the components and patches to the
# kustomization file in spec.path, in the composed order. It restores the file afterwards.
build() {
  local spec=$1 out=$2 dir file backup components status=0
  dir=$(jq -r '.spec.path // "."' "$spec")
  [ -d "$dir" ] || { echo "path $dir does not exist" >"$out.err" && return 1; }
  file="$dir/kustomization.yaml"
  backup="$out.orig"
  if [ -f "$file" ]; then
    cp "$file" "$backup"
  else
    # Flux writes a kustomization for a directory that has none.
    (cd "$dir" && kustomize create --autodetect --recursive) >"$out.err" 2>&1 || return 1
    backup=""
  fi
  components=$(jq -r '.spec.components // [] | .[]' "$spec")
  if [ -n "$components" ]; then
    # shellcheck disable=SC2086
    (cd "$dir" && kustomize edit add component $components) >"$out.err" 2>&1 || status=1
  fi
  if [ "$status" = 0 ] && [ "$(jq '.spec.patches // [] | length' "$spec")" != 0 ]; then
    if grep -q '^patches:' "$file"; then
      echo "$file already has patches, so the check cannot add the blueprint patches" >"$out.err"
      status=1
    else
      printf '\npatches: %s\n' "$(jq -c '.spec.patches' "$spec")" >>"$file"
    fi
  fi
  if [ "$status" = 0 ]; then
    kustomize build "$dir" >"$out" 2>"$out.err" || status=1
  fi
  if [ -n "$backup" ]; then cp "$backup" "$file"; else rm -f "$file"; fi
  return "$status"
}

# normalize prints manifests with their documents in a fixed order. Flux does not apply them in the
# order that kustomize prints them, so a change of order alone is not a difference.
normalize() {
  awk '
    function flush() { if (doc != "") { gsub(/\n/, "\001", doc); print doc } doc = "" }
    /^---$/ { flush(); next }
    { doc = doc $0 "\n" }
    END { flush() }
  ' "$1" | LC_ALL=C sort | awk '{ gsub(/\001/, "\n"); printf "%s---\n", $0 }'
}

# accepted succeeds when accepted-differences.txt lists the difference for this core and platform.
accepted() {
  local name=$1 core platform kustomization reason
  while IFS='|' read -r core platform kustomization reason; do
    case "$core" in '' | '#'*) continue ;; esac
    [ -n "$reason" ] || continue
    # shellcheck disable=SC2254
    case "$CORE" in $core | $core.*) ;; *) continue ;; esac
    # shellcheck disable=SC2254
    case "$PLATFORM" in $platform) ;; *) continue ;; esac
    # shellcheck disable=SC2254
    case "$name" in $kustomization) return 0 ;; esac
  done <"$HERE/accepted-differences.txt"
  return 1
}

# differ records a difference from the reference unless the list accepts it.
differ() {
  if accepted "$1"; then
    echo "accepted difference: $CORE $PLATFORM $1" >>"$RESULT.log"
    return
  fi
  record "$1" "$2"
}

# worker checks one core tag on one platform, in its own copy of core and its own HOME.
worker() {
  CORE=$1 PLATFORM=$2
  CONTEXT="check-$PLATFORM"
  local dir="$WORK/run/$CORE-$PLATFORM" values common name
  RESULT="$dir/result"
  mkdir -p "$dir/home"
  cp -R "$WORK/core/$CORE" "$dir/core"
  : >"$RESULT"
  : >"$RESULT.log"

  values=$(values_file "$CORE" "$PLATFORM.yaml")
  common=$(values_file "$CORE" _common.yaml)
  if [ ! -f "$values" ]; then
    record - "no values file: add .github/older-blueprints/values/$PLATFORM.yaml"
    return
  fi

  export HOME="$dir/home"
  cd "$dir/core"
  git init -q
  if grep -q '^version: v1alpha1' windsor.yaml; then
    "$WORK/bin/windsor" migrate >"$dir/err" 2>&1 || { record - "migrate: $(first_line "$dir/err")" && return; }
  fi
  # init needs the required values, so the file exists before it runs.
  mkdir -p "contexts/$CONTEXT"
  cat "$common" "$values" >"contexts/$CONTEXT/values.yaml"
  "$WORK/bin/windsor" init "$CONTEXT" --platform "$PLATFORM" >"$dir/err" 2>&1 ||
    { record - "init: $(first_line "$dir/err")" && return; }

  if ! compose "$WORK/bin/windsor" "$dir/new"; then
    record - "compose: $(first_line "$dir/new/err")"
    return
  fi
  local has_ref=1
  if ! compose "$WORK/bin/windsor-ref" "$dir/ref"; then
    has_ref=0
    differ - "the reference CLI cannot compose, so nothing was compared: $(first_line "$dir/ref/err")"
  fi

  for name in $(jq -r '.[]' "$dir/new/names.json"); do
    if ! build "$dir/new/k-$name.json" "$dir/new/$name.out"; then
      record "$name" "build: $(first_line "$dir/new/$name.out.err")"
      continue
    fi
    [ "$has_ref" = 1 ] || continue
    if [ ! -f "$dir/ref/k-$name.json" ]; then
      differ "$name" "the reference CLI does not compose this kustomization"
      continue
    fi
    # Equal specs on the same tree give equal manifests.
    cmp -s "$dir/new/k-$name.json" "$dir/ref/k-$name.json" && continue
    if ! build "$dir/ref/k-$name.json" "$dir/ref/$name.out"; then
      differ "$name" "the reference build fails: $(first_line "$dir/ref/$name.out.err")"
      continue
    fi
    normalize "$dir/new/$name.out" >"$dir/new/$name.norm"
    normalize "$dir/ref/$name.out" >"$dir/ref/$name.norm"
    if ! diff -u "$dir/ref/$name.norm" "$dir/new/$name.norm" >"$dir/$name.diff"; then
      differ "$name" "manifests differ from the reference: $(grep -E '^[-+][^-+]' "$dir/$name.diff" | head -n 6 | tr '\n' ' ' | cut -c1-400)"
    fi
  done

  if [ "$has_ref" = 1 ]; then
    for name in $(jq -r '.[]' "$dir/ref/names.json"); do
      [ -f "$dir/new/k-$name.json" ] || differ "$name" "this CLI no longer composes this kustomization"
    done
    # Flux substitutes these values after the build, so they are part of the manifests. The keys are
    # required so that a renamed field fails here and does not compare two empty documents. Empty
    # values are dropped, because a newer CLI keeps them and Flux substitutes the same for both.
    local filter='if has("ConfigMaps") and has("FluxSystems") then {ConfigMaps, Substitutions,
      flux: [(.FluxSystems // [])[] | {Name, install: .Install.Substitutions,
      resources: [.Resources[]?.Substitutions]}]} | walk(if type == "object" then
      with_entries(select(.value != "")) else . end) else error("unknown blueprint keys") end'
    if ! jq -S "$filter" "$dir/new/blueprint.json" >"$dir/new/substitutions.json" 2>"$dir/err" ||
      ! jq -S "$filter" "$dir/ref/blueprint.json" >"$dir/ref/substitutions.json" 2>>"$dir/err"; then
      record substitutions "cannot read the substitution values: $(first_line "$dir/err")"
    elif ! diff -u "$dir/ref/substitutions.json" "$dir/new/substitutions.json" >"$dir/substitutions.diff"; then
      differ substitutions "substitution values differ from the reference: $(grep -E '^[-+][^-+]' "$dir/substitutions.diff" | head -n 6 | tr -s ' \n' ' ' | cut -c1-400)"
    fi
  fi
}

# report prints each failure once, with the platforms that share it, and fails if there is one.
report() {
  local all="$WORK/results.tsv"
  cat "$WORK"/run/*/result >"$all"
  cat "$WORK"/run/*/result.log | sort | uniq
  if [ ! -s "$all" ]; then
    echo "All core versions compose, build, and match the reference."
    return 0
  fi
  echo
  echo "Failures by core version and kustomization:"
  awk -F'\t' '
    { key = $1 "\t" $3 "\t" $4; if (!(key in p)) order[++n] = key; p[key] = p[key] " " $2 }
    END {
      for (i = 1; i <= n; i++) {
        split(order[i], f, "\t")
        printf "::error::core %s, platform%s, kustomization %s: %s\n", f[1], p[order[i]], f[2], f[3]
      }
    }
  ' "$all"
  return 1
}

# main resolves the versions, fetches core, builds both CLIs, and runs one worker per pair.
main() {
  local tool tags ref version platform pairs status=0
  for tool in git go gh jq kustomize; do
    command -v "$tool" >/dev/null || die "$tool is not on PATH"
  done

  tags="${CORE_VERSIONS:-}"
  if [ -z "$tags" ]; then
    version=$(releases "$CORE_REPO") || die "cannot read the releases of $CORE_REPO"
    tags=$(echo "$version" | awk -F. '{ m = $1 "." $2; if (!(m in t)) o[++n] = m; t[m] = $0 }
      END { for (i = n; i > 0 && i > n - 2; i--) print t[o[i]] }')
    [ "$(echo "$tags" | grep -c .)" = 2 ] || die "expected two core minors, got: $tags"
  fi
  ref="${REF_VERSION:-}"
  if [ -z "$ref" ]; then
    version=$(releases "$CLI_REPO") || die "cannot read the releases of $CLI_REPO"
    ref=$(echo "$version" | tail -n 1)
    [ -n "$ref" ] || die "no released CLI found"
  fi
  echo "core versions: ${tags//$'\n'/ }"
  echo "reference CLI: $ref"

  export WORK
  WORK=$(mktemp -d "${TMPDIR:-/tmp}/older-blueprints.XXXXXX")
  WORK=$(cd "$WORK" && pwd -P)
  trap '[ -n "${KEEP_WORK:-}" ] || rm -rf "$WORK"; [ -z "${KEEP_WORK:-}" ] || echo "work directory: $WORK"' EXIT
  mkdir -p "$WORK/bin" "$WORK/core" "$WORK/ref-src" "$WORK/run"

  echo "Building the CLI from this checkout and from $ref"
  (cd "$ROOT" && go build -o "$WORK/bin/windsor" ./cmd/windsor) || die "cannot build the CLI"
  git -C "$ROOT" rev-parse -q --verify "refs/tags/$ref" >/dev/null ||
    git -C "$ROOT" fetch -q --depth 1 "https://github.com/$CLI_REPO.git" "refs/tags/$ref:refs/tags/$ref" ||
    die "cannot fetch the CLI tag $ref"
  git -C "$ROOT" archive "refs/tags/$ref" | tar -x -C "$WORK/ref-src"
  (cd "$WORK/ref-src" && go build -o "$WORK/bin/windsor-ref" ./cmd/windsor) || die "cannot build CLI $ref"

  pairs="$WORK/pairs"
  : >"$pairs"
  for version in $tags; do
    git -c advice.detachedHead=false clone -q --depth 1 --branch "$version" \
      "https://github.com/$CORE_REPO.git" "$WORK/core/$version" || die "cannot clone core $version"
    rm -rf "$WORK/core/$version/.git"
    local found=0
    for platform in "$WORK/core/$version"/contexts/_template/facets/platform-*.yaml; do
      [ -f "$platform" ] || continue
      platform=${platform##*/platform-}
      platform=${platform%.yaml}
      [ "$platform" = base ] && continue
      case " ${PLATFORMS:-$platform} " in *" $platform "*) ;; *) continue ;; esac
      echo "$version $platform" >>"$pairs"
      found=$((found + 1))
    done
    [ "$found" -gt 0 ] || die "core $version has no platform to check"
  done

  # Nothing from the shell that runs the check may reach the CLIs.
  local var
  for var in $(compgen -e | grep '^WINDSOR_' || true); do unset "$var"; done

  echo "Checking $(wc -l <"$pairs" | tr -d ' ') core and platform pairs"
  xargs -n 2 -P "${JOBS:-$(getconf _NPROCESSORS_ONLN)}" bash "$HERE/check.sh" worker <"$pairs" || status=1
  report || status=1
  return "$status"
}

if [ "${1:-}" = worker ]; then
  worker "$2" "$3"
else
  main
fi
