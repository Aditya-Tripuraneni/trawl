#!/usr/bin/env bash
# Runs all benchmarks one after the other without anybody watching, for example
# over night. Before each part it waits until the computer is on mains power and
# has nothing else to do; after half an hour it no longer waits for other
# programs, but says so in the log. A part that fails is reported, and the next one runs.
# If the power goes while a part runs, that part is stopped and starts again
# when the power is back. If the battery is below 40% although the charger is
# attached, it does not start another part.
#
# usage: bench/all.sh [PART...]     default: tail linux rollout mix huge
#
#   LOG=FILE    where all output goes (default data/bench-all.log)
#
# First it downloads and builds what is missing and runs every query once on
# Trawl, and ends if any of that fails; later it needs no network. Takes hours.
# Refuses to run with uncommitted changes, because the results name the commit.
# Afterwards: go run ./bench/summary --write README.md
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
log="${LOG:-data/bench-all.log}"
if (($# == 0)); then
  # tail first, because it notices most what the computer has just done, such as
  # deleting the many files of another part.
  set -- tail linux rollout mix huge
fi
for part in "$@"; do
  case "$part" in
    linux | tail | rollout | mix | huge) ;;
    *)
      echo "usage: $0 [tail] [linux] [rollout] [mix] [huge]" >&2
      exit 2
      ;;
  esac
done

commit="$(git rev-parse HEAD)"
unchanged() {
  [[ "$(git rev-parse HEAD)" == "$commit" && -z "$(git status --porcelain -- . ':!bench/results')" ]]
}
if ! unchanged; then
  echo "error: there are uncommitted changes; see git status" >&2
  exit 1
fi

mkdir -p "$(dirname "$log")"
echo "downloading and building what is missing, and checking that Trawl answers every query"
for part in "$@"; do
  case "$part" in
    linux | mix | huge) bench/run.sh "$part" check ;;
    tail) bench/run.sh linux prepare ;;
    rollout) bench/rollout/run.sh --prepare ;;
  esac
done 2>&1 | tee -a "$log"

say() { echo "$(date '+%F %T')  $*" | tee -a "$log"; }

running=
awake=
cleanup() {
  local status=$?
  trap - EXIT
  # The whole process group: a shell passes no signal on to what it waits for.
  if [[ -n "$running" ]]; then
    kill -TERM -- "-$running" 2>/dev/null || true
    wait "$running" 2>/dev/null || true
  fi
  if [[ -n "$awake" ]]; then kill "$awake" 2>/dev/null || true; fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if command -v caffeinate >/dev/null; then
  # -s works on mains power only, so waiting here does not drain a battery.
  caffeinate -s -w $$ &
  awake=$!
fi

on_mains() {
  if ! command -v pmset >/dev/null; then return 0; fi
  [[ "$(pmset -g batt)" == *"'AC Power'"* ]]
}
# In percent; nothing if there is no battery.
battery() {
  if ! command -v pmset >/dev/null; then return 0; fi
  pmset -g batt | awk 'match($0, /[0-9]+%/) { print substr($0, RSTART, RLENGTH - 1); exit }'
}
# What tells afterwards whether somebody used the computer during a part.
usage() {
  uptime | sed 's/.*load/load/'
  if command -v ioreg >/dev/null; then
    ioreg -c IOHIDSystem -d 4 | awk '/"HIDIdleTime"/ { printf ", keyboard or mouse last used %d min ago", $NF / 6e10; exit }'
  fi
}
# What uses the processor, if that is more than one core altogether.
others() {
  ps -A -o %cpu= -o pid= -o comm= | sort -rn | awk '
    { total += $1; if (NR <= 3) top = top sprintf("  %s%% %s (%s)", $1, $3, $2) }
    END { if (total > 100) printf "%d%% of a core in use:%s\n", total, top }'
}
wait_until_ready() {
  local busy quiet=0 reason='' last='' patience=180
  while ((quiet < 3)); do # three times in a row, 10 seconds apart
    if ! on_mains; then
      reason="for mains power" quiet=0
    else
      busy="$(others)"
      if [[ -n "$busy" ]]; then
        reason="for other programs to finish" quiet=0 patience=$((patience - 1))
        if ((patience == 0)); then
          say "WARNING: going on although other programs are running, which affects the results"
          say "$busy"
          return
        fi
      else
        reason='' quiet=$((quiet + 1))
      fi
    fi
    if [[ -n "$reason" && "$reason" != "$last" ]]; then
      say "waiting $reason"
      if [[ "$reason" != *power* ]]; then say "$busy"; fi
      last="$reason"
    fi
    sleep 10
  done
}

command_of() {
  case "$1" in
    linux) echo bench/run.sh linux failover compare ;;
    tail) echo bench/run.sh linux tail ;;
    rollout) echo bench/rollout/run.sh ;;
    mix | huge) echo "bench/run.sh $1 compare" ;;
  esac
}

# Returns 0 if the part succeeded, 1 if it failed, 2 if the power went.
run_part() {
  local command status=0 lost=
  read -ra command <<<"$(command_of "$1")"
  set -m # gives the part a process group of its own
  "${command[@]}" >>"$log" 2>&1 </dev/null &
  running=$!
  set +m
  while kill -0 "$running" 2>/dev/null; do
    if [[ -z "$lost" ]] && ! on_mains; then
      lost=yes
      kill -TERM -- "-$running" 2>/dev/null || true
    fi
    sleep 5
  done
  wait "$running" || status=1
  running=
  if [[ -n "$lost" ]]; then status=2; fi
  return "$status"
}

failed=()
say "Trawl ${commit:0:12}: $*"
for part in "$@"; do
  while true; do
    wait_until_ready
    if ! unchanged; then
      say "error: the repository has changed since the start"
      exit 1
    fi
    charge="$(battery)"
    if ((${charge:-100} < 40)); then
      say "error: the battery is at $charge%; not starting $part"
      exit 1
    fi
    say "$part: started; $(usage | tr -d '\n')"
    began=$SECONDS
    before="$(wc -l <"$log")"
    status=0
    run_part "$part" || status=$?
    took="$(((SECONDS - began) / 60)) min"
    if ((status != 2)); then break; fi
    say "$part: stopped after $took, because the power went"
  done
  if ((status == 0)); then
    say "$part: done in $took; $(usage | tr -d '\n')"
  else
    # Before this script adds something to the log.
    last="$(tail -n "+$((before + 1))" "$log" | tail -5 | sed 's/^/    /')"
    say "$part: FAILED after $took; the last lines are:"
    echo "$last" | tee -a "$log"
    failed+=("$part")
  fi
  # Nothing in here is needed again, and it is large.
  rm -rf -- data/bench.noindex/{linux,tail-linux,mix,huge}
done
if ((${#failed[@]} > 0)); then
  say "FAILED: ${failed[*]}"
  exit 1
fi
say "everything is done; results are in bench/results"
